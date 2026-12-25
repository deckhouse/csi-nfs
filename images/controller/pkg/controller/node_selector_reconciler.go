/*
Copyright 2025 Flant JSC

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	v1alpha1 "github.com/deckhouse/csi-nfs/api/v1alpha1"
	"github.com/deckhouse/csi-nfs/images/controller/pkg/config"
	"github.com/deckhouse/sds-common-lib/logger"
)

const (
	NodeSelectorReconcilerName = "nfs-node-selector-reconciler"
	NFSNodeLabelKey            = "storage.deckhouse.io/csi-nfs-node"
	// NFSv3NodeLabelKey marks the nodes that need rpcbind and rpc.statd. The
	// storage-foundation module selects Deckhouse Engine nodes by it to deliver the
	// two daemons there, so the key is a contract between the modules.
	NFSv3NodeLabelKey = "storage.deckhouse.io/csi-nfs-v3"
	// ControllerNodeLabelKey marks the csi-nfs nodes where csi-controller may run, see ReconcileControllerNodes.
	ControllerNodeLabelKey = "storage.deckhouse.io/csi-nfs-controller-node"
)

var (
	nfsNodeLabels        = map[string]string{NFSNodeLabelKey: ""}
	NFSNodeSelector      = map[string]string{NFSNodeLabelKey: ""}
	controllerNodeLabels = map[string]string{ControllerNodeLabelKey: ""}
	CSIControllerLabel   = map[string]string{"app": "csi-controller"}
	CSINodeLabel         = map[string]string{"app": "csi-nfs"}
	// csiNFSExternalSnapshotterLeaseName must match the Lease external-snapshotter
	// actually creates. The sidecar passes "external-snapshotter-leader-" followed
	// by the driver name (with "/" replaced by "-") to csi-lib-utils leaderelection,
	// which sanitizes it further (see sanitizeLeaseName), so the dots of
	// "nfs.csi.k8s.io" become dashes. If the name is wrong, GetCCSIControllerNodeName
	// fails on every pass that has a csi-controller Pod and ReconcileNodeSelector
	// aborts before it removes a label from any node.
	csiNFSExternalSnapshotterLeaseName = sanitizeLeaseName("external-snapshotter-leader-" + strings.ReplaceAll(NFSStorageClassProvisioner, "/", "-"))
	ModulePodSelectorList              = []map[string]string{
		CSIControllerLabel,
		CSINodeLabel,
	}
	DefaultNodeSelector = &metav1.LabelSelector{
		MatchLabels: map[string]string{
			"kubernetes.io/os": "linux",
		},
	}
)

var leaseNameInvalidChars = regexp.MustCompile(`[^a-zA-Z0-9-]`)

// sanitizeLeaseName mirrors sanitizeName from kubernetes-csi/csi-lib-utils
// leaderelection (leader_election.go): every character outside [a-zA-Z0-9-]
// becomes "-", and "X" is appended if the result ends with "-".
func sanitizeLeaseName(name string) string {
	name = leaseNameInvalidChars.ReplaceAllString(name, "-")
	if strings.HasSuffix(name, "-") {
		name += "X"
	}
	return name
}

func RunNodeSelectorReconciler(mgr manager.Manager, cfg config.Options, log logger.Logger) error {
	return mgr.Add(&nodeSelectorReconciler{
		cl:                mgr.GetClient(),
		clusterWideClient: mgr.GetAPIReader(),
		cfg:               cfg,
		log:               log,
	})
}

type nodeSelectorReconciler struct {
	cl                client.Client
	clusterWideClient client.Reader
	cfg               config.Options
	log               logger.Logger
}

func (r *nodeSelectorReconciler) NeedLeaderElection() bool {
	return true
}

func (r *nodeSelectorReconciler) Start(ctx context.Context) error {
	log := r.log
	for {
		log.Info("Start reconcile of NFS node selectors.")
		err := ReconcileNodeSelector(ctx, r.cl, r.clusterWideClient, log, r.cfg.ControllerNamespace)
		if err != nil {
			log.Error("Failed reconcile of NFS node selectors.", logger.Err(err))
		}
		log.Info("END reconcile of NFS node selectors.")

		if err := ReconcileNFSv3Labels(ctx, r.cl, r.clusterWideClient, log, r.cfg.NFSv3Support); err != nil {
			log.Error("Failed reconcile of NFSv3 node labels.", logger.Err(err))
		}

		log.Info("Start reconcile of csi-controller nodes.")
		err = ReconcileControllerNodes(ctx, r.cl, r.clusterWideClient, log, r.cfg.ControllerNamespace)
		if err != nil {
			log.Error("Failed reconcile of csi-controller nodes.", logger.Err(err))
		}
		log.Info("END reconcile of csi-controller nodes.")

		log.Info("Start reconcile of module pods.")
		err = ReconcileModulePods(ctx, r.cl, r.clusterWideClient, log, r.cfg.ControllerNamespace, NFSNodeSelector, ModulePodSelectorList)
		if err != nil {
			log.Error("Failed reconcile of module pods.", logger.Err(err))
		}
		log.Info("END reconcile of module pods.")

		timer := time.NewTimer(r.cfg.RequeueNodeSelectorInterval * time.Second)

		select {
		case <-ctx.Done():
			log.Info("Context cancelled. Stopping NodeSelectorReconciler.")
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

func ReconcileNodeSelector(ctx context.Context, cl client.Client, clusterWideClient client.Reader, log logger.Logger, namespace string) error {
	log = log.Named("reconcileNodeSelector")

	nfsStorageClasses := &v1alpha1.NFSStorageClassList{}
	err := cl.List(ctx, nfsStorageClasses)
	if err != nil {
		err = fmt.Errorf("[ReconcileNodeSelector] Failed get NFSStorageClasses: %w", err)
		return err
	}

	log.Trace(fmt.Sprintf("found %d NFSStorageClasses: %+v", len(nfsStorageClasses.Items), nfsStorageClasses.Items))

	userNodeSelectorList := GetNodeSelectorFromNFSStorageClasses(log, nfsStorageClasses)
	log.Debug(fmt.Sprintf("user node selector list: %+v", userNodeSelectorList))

	selectedNodes, err := GetNodesBySelectorList(ctx, cl, log, userNodeSelectorList)
	if err != nil {
		err = fmt.Errorf("[reconcileNodeSelector] Failed get nodes by user node selector list: %+v: %w", userNodeSelectorList, err)
		return err
	}

	if len(selectedNodes.Items) != 0 {
		selectedNodeNames := []string{}
		for _, node := range selectedNodes.Items {
			selectedNodeNames = append(selectedNodeNames, node.Name)
		}
		log.Info(fmt.Sprintf("found %d nodes: %v; by user node selector list: %+v.", len(selectedNodes.Items), selectedNodeNames, userNodeSelectorList))
		log.Trace(fmt.Sprintf("nodes: %+v", selectedNodes.Items))

		for _, node := range selectedNodes.Items {
			log.Info(fmt.Sprintf("process labels for node: %s", node.Name))
			err := AddLabelsToNode(ctx, cl, clusterWideClient, log, node, nfsNodeLabels)
			if err != nil {
				err = fmt.Errorf("[reconcileNodeSelector] Failed add labels %+v to node: %s: %w", nfsNodeLabels, node.Name, err)
				return err
			}
		}
	}

	csiNFSNodes, err := GetNodesBySelector(ctx, cl, NFSNodeSelector)
	if err != nil {
		err = fmt.Errorf("[reconcileNodeSelector] Failed get nodes from Kubernetes by selector: %v: %w", NFSNodeSelector, err)
		return err
	}

	nodesToRemove := DiffNodeLists(csiNFSNodes, selectedNodes)

	if len(nodesToRemove.Items) == 0 {
		log.Info("successfully reconciled NFS node selectors.")
		return nil
	}

	nodeNamesToRemove := []string{}
	for _, node := range nodesToRemove.Items {
		nodeNamesToRemove = append(nodeNamesToRemove, node.Name)
	}
	log.Warn(fmt.Sprintf("found nodes that not in selected nodes by user defined node selector list %+v. Remove csi-nfs node label %v from them", userNodeSelectorList, nfsNodeLabels))
	log.Info(fmt.Sprintf("nodes to remove: %v", nodeNamesToRemove))
	log.Trace(fmt.Sprintf("nodes: %+v", nodesToRemove.Items))

	controllerNodeName, err := GetCCSIControllerNodeName(ctx, cl, namespace, csiNFSExternalSnapshotterLeaseName, CSIControllerLabel)
	if err != nil {
		err = fmt.Errorf("[reconcileNodeSelector] Failed get csi-nfs controller node name: %w", err)
		return err
	}

	namespaceList := &corev1.NamespaceList{}
	err = clusterWideClient.List(ctx, namespaceList)
	if err != nil {
		err = fmt.Errorf("[reconcileNodeSelector] Failed get namespaces: %w", err)
		return err
	}
	log.Debug(fmt.Sprintf("found %d namespaces.", len(namespaceList.Items)))

	podsMapWithNFSVolume, err := GetPodsMapWithNFSVolume(ctx, clusterWideClient, log, namespaceList)
	if err != nil {
		err = fmt.Errorf("[reconcileNodeSelector] Failed get pods with NFS volume: %w", err)
		return err
	}
	log.Debug(fmt.Sprintf("pods with NFS volume: %+v", podsMapWithNFSVolume))

	nodesWithoutTLS, err := getNodesWithoutRequiredTLS(ctx, cl)
	if err != nil {
		return fmt.Errorf("[reconcileNodeSelector] %w", err)
	}

	for _, node := range nodesToRemove.Items {
		log.Info(fmt.Sprintf("process remove label for node: %s", node.Name))

		if node.Name == controllerNodeName {
			log.Warn(fmt.Sprintf("node %s is csi-nfs controller node!", node.Name))
			csiControllerRemovable, err := IsCSIControllerRemovable(ctx, clusterWideClient, log, NFSStorageClassProvisioner, namespaceList, nodesWithoutTLS[node.Name])
			if err != nil {
				err = fmt.Errorf("[reconcileNodeSelector] Failed check if can remove csi-nfs controller node: %w", err)
				return err
			}

			if !csiControllerRemovable {
				log.Warn(fmt.Sprintf("skip remove label from csi-nfs controller node: %s", node.Name))
				continue
			}
		}

		log.Info(fmt.Sprintf("check if node %s has pods with NFS volume.", node.Name))

		nodePodsWithNFSVolume, ok := podsMapWithNFSVolume[node.Name]
		if ok && len(nodePodsWithNFSVolume) > 0 {
			nodePodNamesWithNFSVolume := []string{}
			for _, pod := range nodePodsWithNFSVolume {
				nodePodNamesWithNFSVolume = append(nodePodNamesWithNFSVolume, fmt.Sprintf("%s/%s", pod.Namespace, pod.Name))
			}
			log.Warn(fmt.Sprintf("found %d pods with NFS volume for node: %s. Skip remove label.", len(nodePodsWithNFSVolume), node.Name))
			log.Info(fmt.Sprintf("pods with NFS volume on node %s: %v", node.Name, nodePodNamesWithNFSVolume))
			log.Trace(fmt.Sprintf("pods with NFS volume on node %s: %+v", node.Name, nodePodsWithNFSVolume))
			continue
		}

		err := RemoveLabelsFromNode(ctx, cl, clusterWideClient, log, node, nfsNodeLabels)
		if err != nil {
			err = fmt.Errorf("[reconcileNodeSelector] Failed remove labels %+v from node: %s: %w", nfsNodeLabels, node.Name, err)
			return err
		}
	}

	log.Info("successfully reconciled NFS node selectors.")

	return nil
}

// ReconcileNFSv3Labels keeps NFSv3NodeLabelKey on exactly the nodes that carry the
// csi-nfs node label while NFSv3 support is enabled. Losing the label takes rpcbind
// and rpc.statd away from a Deckhouse Engine node, so a node with pods that use NFS
// volumes keeps it: those mounts may be NFSv3 and hold locks.
func ReconcileNFSv3Labels(ctx context.Context, cl client.Client, clusterWideClient client.Reader, log logger.Logger, enabled bool) error {
	log = log.Named("reconcileNFSv3Labels")
	labels := map[string]string{NFSv3NodeLabelKey: ""}

	wanted := newNodeMetadataList()
	if enabled {
		var err error
		if wanted, err = GetNodesBySelector(ctx, cl, NFSNodeSelector); err != nil {
			return fmt.Errorf("get csi-nfs nodes: %w", err)
		}
		for _, node := range wanted.Items {
			if err := AddLabelsToNode(ctx, cl, clusterWideClient, log, node, labels); err != nil {
				return fmt.Errorf("add labels %v to node %s: %w", labels, node.Name, err)
			}
		}
	}

	labeled, err := GetNodesBySelector(ctx, cl, labels)
	if err != nil {
		return fmt.Errorf("get nodes with labels %v: %w", labels, err)
	}
	extra := DiffNodeLists(labeled, wanted)
	if len(extra.Items) == 0 {
		return nil
	}

	namespaces := &corev1.NamespaceList{}
	if err := clusterWideClient.List(ctx, namespaces); err != nil {
		return fmt.Errorf("list namespaces: %w", err)
	}
	podsByNode, err := GetPodsMapWithNFSVolume(ctx, clusterWideClient, log, namespaces)
	if err != nil {
		return fmt.Errorf("get pods with NFS volumes: %w", err)
	}
	for _, node := range extra.Items {
		if pods := len(podsByNode[node.Name]); pods > 0 {
			log.Info(fmt.Sprintf("node %s has %d pods with NFS volumes, keep labels %v", node.Name, pods, labels))
			continue
		}
		if err := RemoveLabelsFromNode(ctx, cl, clusterWideClient, log, node, labels); err != nil {
			return fmt.Errorf("remove labels %v from node %s: %w", labels, node.Name, err)
		}
	}
	return nil
}

// ReconcileControllerNodes labels the nodes where csi-controller may run: all csi-nfs nodes, but without those that
// cannot serve RPC-with-TLS if a class needs it. One csi-controller creates and deletes the volumes of all classes, and
// a volume without TLS can be created from any node. A class that is being deleted stays until its volumes are gone, so
// it counts too. If no node with RPC-with-TLS can take the Pod, all csi-nfs nodes are labeled to keep the other classes working.
// A node keeps the label while csi-controller may not leave it.
func ReconcileControllerNodes(ctx context.Context, cl client.Client, reader client.Reader, log logger.Logger, namespace string) error {
	log = log.Named("ReconcileControllerNodes")

	csiNFSNodes, err := GetNodesBySelector(ctx, cl, NFSNodeSelector)
	if err != nil {
		return fmt.Errorf("[ReconcileControllerNodes] failed to list the csi-nfs nodes: %w", err)
	}
	labeledNodes, err := GetNodesBySelector(ctx, cl, controllerNodeLabels)
	if err != nil {
		return fmt.Errorf("[ReconcileControllerNodes] failed to list the csi-controller nodes: %w", err)
	}
	nodesWithoutTLS, err := getNodesWithoutRequiredTLS(ctx, cl)
	if err != nil {
		return fmt.Errorf("[ReconcileControllerNodes] %w", err)
	}

	pods := &corev1.PodList{}
	if err := cl.List(ctx, pods, client.InNamespace(namespace), client.MatchingLabels(CSIControllerLabel)); err != nil {
		return fmt.Errorf("[ReconcileControllerNodes] failed to list the csi-controller pods: %w", err)
	}

	occupied := map[string]bool{}
	for _, pod := range pods.Items {
		occupied[pod.Spec.NodeName] = true
	}
	nodeList := &corev1.NodeList{}
	if err := reader.List(ctx, nodeList, client.MatchingLabels(NFSNodeSelector)); err != nil {
		return fmt.Errorf("[ReconcileControllerNodes] failed to get the csi-nfs nodes: %w", err)
	}
	nodes := make(map[string]*corev1.Node, len(nodeList.Items))
	for i := range nodeList.Items {
		nodes[nodeList.Items[i].Name] = &nodeList.Items[i]
	}

	// placeable are the nodes that do not repel csi-controller, allowed are those of them that serve every class.
	placeable, allowed := &metav1.PartialObjectMetadataList{}, &metav1.PartialObjectMetadataList{}
	found := false
	for _, item := range csiNFSNodes.Items {
		node := nodes[item.Name]
		if node == nil {
			continue
		}
		taints := untoleratedTaints(node, pods)
		// The label of a node with a taint of its own would only make the second replica wait for this node. Kubernetes
		// sets and removes the node.kubernetes.io taints itself, so they do not change the label.
		if !occupied[item.Name] && slices.ContainsFunc(taints, func(t corev1.Taint) bool { return !strings.HasPrefix(t.Key, "node.kubernetes.io/") }) {
			continue
		}
		placeable.Items = append(placeable.Items, item)
		if nodesWithoutTLS[item.Name] {
			continue
		}
		allowed.Items = append(allowed.Items, item)
		found = found || (len(taints) == 0 && !node.Spec.Unschedulable && isNodeReady(node))
	}
	if !found {
		if len(nodesWithoutTLS) > 0 {
			log.Warn("no csi-nfs node with RPC-with-TLS can take csi-controller: csi-controller may run on any csi-nfs node, volumes with TLS are not created.")
		}
		allowed = placeable
		if len(placeable.Items) == 0 {
			allowed = csiNFSNodes
		}
	}

	// The labels are added first, so that csi-controller always has a node.
	for _, node := range allowed.Items {
		if err := AddLabelsToNode(ctx, cl, reader, log, node, controllerNodeLabels); err != nil {
			return fmt.Errorf("[ReconcileControllerNodes] failed to label node %s: %w", node.Name, err)
		}
	}
	nodesToRemove := DiffNodeLists(labeledNodes, allowed)
	if len(nodesToRemove.Items) == 0 {
		return nil
	}
	namespaces := &corev1.NamespaceList{}
	if err := reader.List(ctx, namespaces); err != nil {
		return fmt.Errorf("[ReconcileControllerNodes] failed to list the namespaces: %w", err)
	}
	for _, node := range nodesToRemove.Items {
		if occupied[node.Name] {
			removable, err := IsCSIControllerRemovable(ctx, reader, log, NFSStorageClassProvisioner, namespaces, nodesWithoutTLS[node.Name])
			if err != nil {
				return fmt.Errorf("[ReconcileControllerNodes] %w", err)
			}
			if !removable {
				continue
			}
		}
		if err := RemoveLabelsFromNode(ctx, cl, reader, log, node, controllerNodeLabels); err != nil {
			return fmt.Errorf("[ReconcileControllerNodes] failed to remove the label from node %s: %w", node.Name, err)
		}
	}
	return nil
}

// untoleratedTaints returns the taints that keep csi-controller off the node. The tolerations are those of its pods.
func untoleratedTaints(node *corev1.Node, pods *corev1.PodList) []corev1.Taint {
	if len(pods.Items) == 0 {
		return nil
	}
	var taints []corev1.Taint
	for _, taint := range node.Spec.Taints {
		tolerated := slices.ContainsFunc(pods.Items[0].Spec.Tolerations, func(t corev1.Toleration) bool {
			return t.ToleratesTaint(klog.Background(), &taint, false)
		})
		if taint.Effect != corev1.TaintEffectPreferNoSchedule && !tolerated {
			taints = append(taints, taint)
		}
	}
	return taints
}

func isNodeReady(node *corev1.Node) bool {
	return slices.ContainsFunc(node.Status.Conditions, func(c corev1.NodeCondition) bool {
		return c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue
	})
}

func GetNodeSelectorFromNFSStorageClasses(log logger.Logger, nfsStorageClasses *v1alpha1.NFSStorageClassList) []*metav1.LabelSelector {
	log = log.Named("GetNodeSelectorFromNFSStorageClasses")

	if len(nfsStorageClasses.Items) == 0 {
		log.Debug(fmt.Sprintf("no NFSStorageClasses found. Return default NodeSelector %+v.", DefaultNodeSelector))
		return []*metav1.LabelSelector{DefaultNodeSelector}
	}

	nodeSelectorList := []*metav1.LabelSelector{}
	for _, nfsStorageClass := range nfsStorageClasses.Items {
		log.Debug(fmt.Sprintf("process NFSStorageClass %s.", nfsStorageClass.Name))
		hasNodeSelector := nfsStorageClass.Spec.WorkloadNodes != nil && nfsStorageClass.Spec.WorkloadNodes.NodeSelector != nil
		if !hasNodeSelector && !nfsStorageClass.UsesTLS() {
			log.Debug(fmt.Sprintf("NFSStorageClass %s has not NodeSelector. Return default NodeSelector %+v.", nfsStorageClass.Name, DefaultNodeSelector))
			return []*metav1.LabelSelector{DefaultNodeSelector}
		}
		nodeSelector := nfsStorageClass.EffectiveNodeSelector(DefaultNodeSelector)
		log.Debug(fmt.Sprintf("add NodeSelector %+v from NFSStorageClass %s.", nodeSelector, nfsStorageClass.Name))
		nodeSelectorList = append(nodeSelectorList, nodeSelector)
	}

	// TODO: make unique nodeSelectorList
	return nodeSelectorList
}

func GetNodesBySelectorList(ctx context.Context, cl client.Client, log logger.Logger, nodeSelectorList []*metav1.LabelSelector) (*metav1.PartialObjectMetadataList, error) {
	log = log.Named("GetNodesBySelectorList")

	allSelectedNodes := &metav1.PartialObjectMetadataList{}
	allSelectedNodesMap := map[string]metav1.PartialObjectMetadata{}

	for _, nodeSelector := range nodeSelectorList {
		log.Trace(fmt.Sprintf("process node selector: %+v", nodeSelector))
		selector, err := metav1.LabelSelectorAsSelector(nodeSelector)
		if err != nil {
			err = fmt.Errorf("[GetNodesBySelectorList] Failed convert selector %+v to labels.Selector: %w", nodeSelector, err)
			return nil, err
		}
		log.Trace(fmt.Sprintf("successfully convert selector %+v to labels.Selector: %+v", nodeSelector, selector))

		selectedNodes := newNodeMetadataList()
		err = cl.List(ctx, selectedNodes, &client.ListOptions{LabelSelector: selector})
		if err != nil {
			err = fmt.Errorf("[GetNodesBySelectorList] Failed get nodes from Kubernetes by labels.Selector: %+v: %w", nodeSelector, err)
			return nil, err
		}

		log.Debug(fmt.Sprintf("found %d nodes: by selector: %+v.", len(selectedNodes.Items), nodeSelector))
		log.Trace(fmt.Sprintf("nodes: %+v", selectedNodes.Items))

		for _, node := range selectedNodes.Items {
			log.Debug(fmt.Sprintf("process node: %s", node.Name))
			if _, ok := allSelectedNodesMap[node.Name]; !ok {
				log.Debug(fmt.Sprintf("add node %s to allSelectedNodes.", node.Name))
				allSelectedNodesMap[node.Name] = node
				allSelectedNodes.Items = append(allSelectedNodes.Items, node)
			}
		}
	}

	return allSelectedNodes, nil
}

func newNodeMetadataList() *metav1.PartialObjectMetadataList {
	nodes := &metav1.PartialObjectMetadataList{}
	nodes.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("NodeList"))
	return nodes
}

func GetNodesBySelector(ctx context.Context, cl client.Client, nodeSelector map[string]string) (*metav1.PartialObjectMetadataList, error) {
	selectedK8sNodes := newNodeMetadataList()
	err := cl.List(ctx, selectedK8sNodes, client.MatchingLabels(nodeSelector))
	return selectedK8sNodes, err
}

func AddLabelsToNode(ctx context.Context, cl client.Client, reader client.Reader, log logger.Logger, node metav1.PartialObjectMetadata, labels map[string]string) error {
	log = log.Named("AddLabelsToNode")

	log.Debug(fmt.Sprintf("node labels: %+v", node.Labels))
	_, added := AddLabelsIfNeeded(log, node.Labels, labels)
	if !added {
		log.Debug(fmt.Sprintf("node %s already has labels %v. Skip add labels to node.", node.Name, labels))
		return nil
	}
	log.Info(fmt.Sprintf("node %s has not labels %v. Add labels to node.", node.Name, labels))
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latestNode := &corev1.Node{}
		if err := reader.Get(ctx, types.NamespacedName{Name: node.Name}, latestNode); err != nil {
			return err
		}

		latestNode.Labels, added = AddLabelsIfNeeded(log, latestNode.Labels, labels)
		if added {
			return cl.Update(ctx, latestNode)
		}

		return nil
	})
}

func AddLabelsIfNeeded(log logger.Logger, originalLabels, labelsToAdd map[string]string) (map[string]string, bool) {
	log = log.Named("AddLabelsIfNeeded")

	added := false

	if originalLabels == nil {
		added = true
		return labelsToAdd, added
	}

	for key, value := range labelsToAdd {
		log.Debug(fmt.Sprintf("check label %s=%s", key, value))
		originalValue, ok := originalLabels[key]
		if !ok || originalValue != value {
			log.Debug(fmt.Sprintf("add label %s=%s", key, value))
			originalLabels[key] = value
			added = true
		}
	}

	return originalLabels, added
}

func DiffNodeLists(leftList, rightList *metav1.PartialObjectMetadataList) metav1.PartialObjectMetadataList {
	var diff metav1.PartialObjectMetadataList

	for _, leftNode := range leftList.Items {
		if !ContainsNode(rightList, leftNode.Name) {
			diff.Items = append(diff.Items, leftNode)
		}
	}
	return diff
}

func ContainsNode(nodeList *metav1.PartialObjectMetadataList, nodeName string) bool {
	for _, item := range nodeList.Items {
		if item.Name == nodeName {
			return true
		}
	}
	return false
}

// TODO: Move to sds-local-volume
// func FilterVolumeAttachments(log logger.Logger, volumeAttachments *storagev1.VolumeAttachmentList, nodesToRemove corev1.NodeList, provisioner string) map[string][]storagev1.VolumeAttachment {
// 	// filteredVolumeAttachments := map[string]storagev1.VolumeAttachmentList{}
// 	filteredVolumeAttachments := map[string][]storagev1.VolumeAttachment{}

// 	for _, volumeAttachment := range volumeAttachments.Items {
// 		log.Debug(fmt.Sprintf("[FilterVolumeAttachments] Check volume attachment: %+v", volumeAttachment))
// 		if volumeAttachment.Spec.Source.PersistentVolumeName == nil {
// 			log.Debug(fmt.Sprintf("[FilterVolumeAttachments] Skip volume attachment %s. PersistentVolumeName is nil.", volumeAttachment.Name))
// 			continue
// 		}
// 		if !volumeAttachment.Status.Attached {
// 			log.Debug(fmt.Sprintf("[FilterVolumeAttachments] Skip volume attachment %s. Not attached.", volumeAttachment.Name))
// 			continue
// 		}

// 		if volumeAttachment.Spec.Attacher != provisioner {
// 			log.Debug(fmt.Sprintf("[FilterVolumeAttachments] Skip volume attachment %s. Attacher %s != %s.", volumeAttachment.Name, volumeAttachment.Spec.Attacher, provisioner))
// 			continue
// 		}

// 		if volumeAttachment.Spec.NodeName == "" {
// 			log.Debug(fmt.Sprintf("[FilterVolumeAttachments] Skip volume attachment %s. NodeName is nil.", volumeAttachment.Name))
// 			continue
// 		}

// 		if !ContainsNode(&nodesToRemove, corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: volumeAttachment.Spec.NodeName}}) {
// 			log.Debug(fmt.Sprintf("[FilterVolumeAttachments] Skip volume attachment %s. Node %s not in nodesToRemove.", volumeAttachment.Name, volumeAttachment.Spec.NodeName))
// 			continue
// 		}

// 		nodeName := volumeAttachment.Spec.NodeName
// 		log.Debug(fmt.Sprintf("[FilterVolumeAttachments] Add volume attachment %s to filteredVolumeAttachments for node %s.", volumeAttachment.Name, nodeName))

// 		filteredVolumeAttachments[nodeName] = append(filteredVolumeAttachments[nodeName], volumeAttachment)

// 	}

// 	return filteredVolumeAttachments
// }

func GetPodsMapWithNFSVolume(ctx context.Context, clusterWideClient client.Reader, log logger.Logger, namespaceList *corev1.NamespaceList) (map[string][]corev1.Pod, error) {
	log = log.Named("GetPodsMapWithNFSVolume")

	podsMapWithNFSVolume := map[string][]corev1.Pod{}

	for i := 0; i < len(namespaceList.Items); i++ {
		namespace := &namespaceList.Items[i]
		log.Debug(fmt.Sprintf("get pods for namespace %s.", namespace.Name))
		pods := &corev1.PodList{}
		err := clusterWideClient.List(ctx, pods, client.InNamespace(namespace.Name))

		if err != nil {
			err = fmt.Errorf("[GetPodsMapWithNFSVolume] Failed get pods in namespace %s: %w", namespace.Name, err)
			return nil, err
		}
		log.Debug(fmt.Sprintf("found %d pods in namespace %s.", len(pods.Items), namespace.Name))

		for i := 0; i < len(pods.Items); i++ {
			pod := &pods.Items[i]

			log.Debug(fmt.Sprintf("check pod %s/%s.", pod.Namespace, pod.Name))
			log.Trace(fmt.Sprintf("pod volumes: %+v", pod.Spec.Volumes))

			for j := 0; j < len(pod.Spec.Volumes); j++ {
				volume := &pod.Spec.Volumes[j]
				log.Debug(fmt.Sprintf("check volume %s for pod %s/%s.", volume.Name, pod.Namespace, pod.Name))
				usesNFS, err := podVolumeUsesNFS(ctx, clusterWideClient, pod, volume)
				if err != nil {
					return nil, err
				}
				if usesNFS {
					log.Debug(fmt.Sprintf("pod %s/%s has volume with NFS storage provisioner. Append pod to podsMapWithNFSVolume on node %s.", pod.Namespace, pod.Name, pod.Spec.NodeName))
					podsMapWithNFSVolume[pod.Spec.NodeName] = append(podsMapWithNFSVolume[pod.Spec.NodeName], *pod)
					break
				}
			}
		}
	}

	return podsMapWithNFSVolume, nil
}

func RemoveLabelsFromNode(ctx context.Context, cl client.Client, reader client.Reader, log logger.Logger, node metav1.PartialObjectMetadata, labels map[string]string) error {
	log = log.Named("RemoveLabelFromNode")

	log.Debug(fmt.Sprintf("node labels: %+v", node.Labels))
	_, removed := RemoveLabelsIfNeeded(log, node.Labels, labels)
	if !removed {
		return nil
	}
	log.Info(fmt.Sprintf("remove labels %v from node: %s", labels, node.Name))
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latestNode := &corev1.Node{}
		if err := reader.Get(ctx, types.NamespacedName{Name: node.Name}, latestNode); err != nil {
			return err
		}

		latestNode.Labels, removed = RemoveLabelsIfNeeded(log, latestNode.Labels, labels)
		if removed {
			return cl.Update(ctx, latestNode)
		}

		return nil
	})
}

func RemoveLabelsIfNeeded(log logger.Logger, originalLabels, labelsToRemove map[string]string) (map[string]string, bool) {
	log = log.Named("RemoveLabelsfNeeded")

	removed := false

	if originalLabels == nil {
		return originalLabels, removed
	}

	for key := range labelsToRemove {
		log.Debug(fmt.Sprintf("check label %s.", key))
		if _, ok := originalLabels[key]; ok {
			log.Debug(fmt.Sprintf("remove label %s", key))
			delete(originalLabels, key)
			removed = true
		}
	}

	return originalLabels, removed
}

func GetCCSIControllerNodeName(ctx context.Context, cl client.Client, namespace, leaseName string, csiControllerLabel map[string]string) (string, error) {
	csiControllerPodList := &corev1.PodList{}
	err := cl.List(ctx, csiControllerPodList, client.InNamespace(namespace), client.MatchingLabels(csiControllerLabel))
	if err != nil {
		err = fmt.Errorf("[GetCCSIControllerNodeName] Failed get csi controller pod: %w", err)
		return "", err
	}

	if len(csiControllerPodList.Items) == 0 {
		return "", nil
	}

	lease := &coordinationv1.Lease{}
	err = cl.Get(ctx, client.ObjectKey{Namespace: namespace, Name: leaseName}, lease)
	if err != nil {
		err = fmt.Errorf("[GetCCSIControllerNodeName] Failed get lease: %s/%s: %w", namespace, leaseName, err)
		return "", err
	}

	if lease.Spec.HolderIdentity == nil {
		return "", fmt.Errorf("[GetCCSIControllerNodeName] HolderIdentity is nil in lease: %s", leaseName)
	}

	return *lease.Spec.HolderIdentity, nil
}

func GetPendingVolumeSnapshots(ctx context.Context, clusterWideClient client.Reader, log logger.Logger, provisioner string, namespaceList *corev1.NamespaceList) ([]snapshotv1.VolumeSnapshot, error) {
	log = log.Named("GetPendingVolumeSnapshots")

	var pendingSnapshots []snapshotv1.VolumeSnapshot

	for _, namespace := range namespaceList.Items {
		log.Debug(fmt.Sprintf("get volumesnapshots for namespace %s.", namespace.Name))
		volumeSnapshots := &snapshotv1.VolumeSnapshotList{}
		err := clusterWideClient.List(ctx, volumeSnapshots, client.InNamespace(namespace.Name))
		if err != nil {
			err = fmt.Errorf("[GetPendingVolumeSnapshots] Failed get volumesnapshots in namespace %s: %w", namespace.Name, err)
			return nil, err
		}

		log.Debug(fmt.Sprintf("found %d volumesnapshots in namespace %s.", len(volumeSnapshots.Items), namespace.Name))

		for _, snapshot := range volumeSnapshots.Items {
			if snapshot.Status != nil && snapshot.Status.ReadyToUse != nil && *snapshot.Status.ReadyToUse {
				continue
			}

			log.Info(fmt.Sprintf("found pending volumesnapshot %s/%s.", snapshot.Namespace, snapshot.Name))
			log.Debug(fmt.Sprintf("volumesnapshot: %+v", snapshot))

			if snapshot.Spec.Source.PersistentVolumeClaimName == nil {
				continue
			}

			pvc := &corev1.PersistentVolumeClaim{}
			err = clusterWideClient.Get(ctx, client.ObjectKey{Namespace: snapshot.Namespace, Name: *snapshot.Spec.Source.PersistentVolumeClaimName}, pvc)
			if apierrors.IsNotFound(err) {
				// There is nothing to take the snapshot of.
				continue
			}
			if err != nil {
				err = fmt.Errorf("[GetPendingVolumeSnapshots] Failed get pvc %s/%s for snapshot %s/%s: %v", snapshot.Namespace, *snapshot.Spec.Source.PersistentVolumeClaimName, snapshot.Namespace, snapshot.Name, err)
				return nil, err
			}
			log.Info(fmt.Sprintf("found PVC %s/%s for volumesnapshot %s/%s.", pvc.Namespace, pvc.Name, snapshot.Namespace, snapshot.Name))
			log.Debug(fmt.Sprintf("PVC: %+v", pvc))

			usesDriver, err := claimUsesDriver(ctx, clusterWideClient, pvc, provisioner)
			if client.IgnoreNotFound(err) != nil {
				return nil, fmt.Errorf("[GetPendingVolumeSnapshots] volumesnapshot %s/%s: %w", snapshot.Namespace, snapshot.Name, err)
			}
			if usesDriver {
				log.Debug(fmt.Sprintf("PVC %s/%s has NFS storage provisioner. Append volumesnapshot %s/%s to pendingSnapshots.", pvc.Namespace, pvc.Name, snapshot.Namespace, snapshot.Name))
				pendingSnapshots = append(pendingSnapshots, snapshot)
			}
		}
	}

	return pendingSnapshots, nil
}

func GetPendingPersistentVolumeClaims(ctx context.Context, clusterWideClient client.Reader, log logger.Logger, provisioner string, namespaceList *corev1.NamespaceList) ([]corev1.PersistentVolumeClaim, error) {
	log = log.Named("GetPendingPersistentVolumeClaims")

	var pendingPVCs []corev1.PersistentVolumeClaim

	for _, namespace := range namespaceList.Items {
		persistentVolumeClaimList := &corev1.PersistentVolumeClaimList{}
		err := clusterWideClient.List(ctx, persistentVolumeClaimList, client.InNamespace(namespace.Name))
		if err != nil {
			err = fmt.Errorf("[GetPendingPersistentVolumeClaims] Failed get persistent volume claims in namespace %s: %w", namespace.Name, err)
			return nil, err
		}

		log.Debug(fmt.Sprintf("found %d persistent volume claims in namespace %s.", len(persistentVolumeClaimList.Items), namespace.Name))

		for _, pvc := range persistentVolumeClaimList.Items {
			if pvc.Status.Phase == corev1.ClaimPending {
				log.Info(fmt.Sprintf("found pending PVC %s/%s.", pvc.Namespace, pvc.Name))
				log.Debug(fmt.Sprintf("PVC: %+v", pvc))

				if pvc.Annotations["volume.kubernetes.io/storage-provisioner"] == provisioner {
					log.Info(fmt.Sprintf("PVC %s/%s has NFS storage provisioner. Append PVC %s/%s to pendingPVCs.", pvc.Namespace, pvc.Name, pvc.Namespace, pvc.Name))
					pendingPVCs = append(pendingPVCs, pvc)
				}
			}
		}
	}

	return pendingPVCs, nil
}

// getNodesWithoutRequiredTLS returns the names of the nodes that cannot serve RPC-with-TLS, if any NFSStorageClass
// needs it.
func getNodesWithoutRequiredTLS(ctx context.Context, cl client.Client) (map[string]bool, error) {
	nfsStorageClasses := &v1alpha1.NFSStorageClassList{}
	if err := cl.List(ctx, nfsStorageClasses); err != nil {
		return nil, fmt.Errorf("failed to list NFSStorageClasses: %w", err)
	}
	if !slices.ContainsFunc(nfsStorageClasses.Items, func(c v1alpha1.NFSStorageClass) bool { return c.UsesTLS() }) {
		return nil, nil
	}
	nodes, err := GetNodesBySelector(ctx, cl, map[string]string{v1alpha1.TLSHandshakeNodeLabelKey: v1alpha1.TLSHandshakeUnsupported})
	if err != nil {
		return nil, fmt.Errorf("failed to list the nodes without RPC-with-TLS: %w", err)
	}
	names := make(map[string]bool, len(nodes.Items))
	for _, node := range nodes.Items {
		names[node.Name] = true
	}
	return names, nil
}

// canBeTakenWithoutTLS reports whether the snapshot can be taken on a node without RPC-with-TLS: its source volume exists
// and is mounted without TLS.
func canBeTakenWithoutTLS(ctx context.Context, reader client.Reader, snapshot *snapshotv1.VolumeSnapshot) (bool, error) {
	pvc := &corev1.PersistentVolumeClaim{}
	key := client.ObjectKey{Namespace: snapshot.Namespace, Name: *snapshot.Spec.Source.PersistentVolumeClaimName}
	if err := reader.Get(ctx, key, pvc); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	if pvc.Spec.VolumeName == "" {
		return false, nil
	}
	pv := &corev1.PersistentVolume{}
	if err := reader.Get(ctx, client.ObjectKey{Name: pvc.Spec.VolumeName}, pv); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	return !slices.ContainsFunc(pv.Spec.MountOptions, func(o string) bool { return strings.HasPrefix(o, "xprtsec=") }), nil
}

// IsCSIControllerRemovable reports whether csi-controller may leave its node. On a node without the RPC-with-TLS that a
// class needs, only the snapshots that can be taken there keep it. A volume or a snapshot with TLS is never completed
// there and would hold csi-controller forever.
func IsCSIControllerRemovable(ctx context.Context, clusterWideClient client.Reader, log logger.Logger, provisioner string, namespaceList *corev1.NamespaceList, nodeWithoutTLS bool) (bool, error) {
	log = log.Named("CheckIfCanRemoveControllerNode")

	pendingSnapshots, err := GetPendingVolumeSnapshots(ctx, clusterWideClient, log, provisioner, namespaceList)
	if err != nil {
		err = fmt.Errorf("[CheckIfCanRemoveControllerNode] Failed get pending volumesnapshots: %w", err)
		return false, err
	}

	if nodeWithoutTLS {
		snapshots := pendingSnapshots
		pendingSnapshots = nil
		for i := range snapshots {
			canBeTaken, err := canBeTakenWithoutTLS(ctx, clusterWideClient, &snapshots[i])
			if err != nil {
				return false, fmt.Errorf("[CheckIfCanRemoveControllerNode] failed to get the volume of volumesnapshot %s/%s: %w", snapshots[i].Namespace, snapshots[i].Name, err)
			}
			if canBeTaken {
				pendingSnapshots = append(pendingSnapshots, snapshots[i])
			}
		}
	}

	if len(pendingSnapshots) > 0 {
		pendingSnapshotNames := []string{}
		for _, snapshot := range pendingSnapshots {
			pendingSnapshotNames = append(pendingSnapshotNames, fmt.Sprintf("%s/%s", snapshot.Namespace, snapshot.Name))
		}
		log.Warn(fmt.Sprintf("found %d pending volumesnapshots: %v", len(pendingSnapshots), pendingSnapshotNames))
		log.Debug(fmt.Sprintf("pending volumesnapshots: %+v", pendingSnapshots))
		return false, nil
	}

	if nodeWithoutTLS {
		return true, nil
	}

	pendingPVCs, err := GetPendingPersistentVolumeClaims(ctx, clusterWideClient, log, provisioner, namespaceList)
	if err != nil {
		err = fmt.Errorf("[CheckIfCanRemoveControllerNode] Failed get pending persistent volume claims: %w", err)
		return false, err
	}

	if len(pendingPVCs) > 0 {
		pendingPVCNames := []string{}
		for _, pvc := range pendingPVCs {
			pendingPVCNames = append(pendingPVCNames, fmt.Sprintf("%s/%s", pvc.Namespace, pvc.Name))
		}
		log.Warn(fmt.Sprintf("found %d pending persistent volume claims: %v", len(pendingPVCs), pendingPVCNames))
		log.Debug(fmt.Sprintf("pending persistent volume claims: %+v", pendingPVCs))
		return false, nil
	}

	return true, nil
}

func ReconcileModulePods(
	ctx context.Context,
	cl client.Client,
	clusterWideClient client.Reader,
	log logger.Logger,
	moduleNamespace string,
	nodeSelector map[string]string,
	modulePodSelectorList []map[string]string,
) error {
	log = log.Named("ReconcileModulePods")

	modulePods := &corev1.PodList{}
	err := cl.List(ctx, modulePods, client.InNamespace(moduleNamespace))
	if err != nil {
		err = fmt.Errorf("[ReconcileModulePods] Failed get module pods: %w", err)
		return err
	}

	csiNFSNodes, err := GetNodesBySelector(ctx, cl, nodeSelector)
	if err != nil {
		err = fmt.Errorf("[ReconcileModulePods] Failed get nodes from Kubernetes by selector: %+v: %w", nodeSelector, err)
		return err
	}
	log.Trace(fmt.Sprintf("csi-nfs nodes: %+v", csiNFSNodes.Items))

	csiNFSNodeNamesMap := map[string]struct{}{}
	csiNFSNodeNames := []string{}
	for _, node := range csiNFSNodes.Items {
		csiNFSNodeNamesMap[node.Name] = struct{}{}
		csiNFSNodeNames = append(csiNFSNodeNames, node.Name)
	}
	log.Info(fmt.Sprintf("csi-nfs node names: %v", csiNFSNodeNames))
	log.Debug(fmt.Sprintf("csi-nfs node names map: %+v", csiNFSNodeNamesMap))

	controllerNodes, err := GetNodesBySelector(ctx, cl, controllerNodeLabels)
	if err != nil {
		return fmt.Errorf("[ReconcileModulePods] failed to list the csi-controller nodes: %w", err)
	}

	csiControllerPods := []*corev1.Pod{}
	for i := 0; i < len(modulePods.Items); i++ {
		pod := &modulePods.Items[i]
		podMatchSelector := false
		log.Debug(fmt.Sprintf("reconcile pod %s/%s. Pod assigned to node: %s. And has labels: %+v", pod.Namespace, pod.Name, pod.Spec.NodeName, pod.Labels))
		log.Trace(fmt.Sprintf("pod: %+v", pod))
		if pod.Spec.NodeName == "" {
			log.Debug(fmt.Sprintf("skip pod %s/%s. NodeName is empty.", pod.Namespace, pod.Name))
			continue
		}

		for _, selector := range modulePodSelectorList {
			log.Debug(fmt.Sprintf("check pod %s/%s with labels %+v match selector %+v.", pod.Namespace, pod.Name, pod.Labels, selector))
			if isPodMatchLabels(pod, selector) {
				log.Debug(fmt.Sprintf("pod %s/%s match selector %+v.", pod.Namespace, pod.Name, selector))
				podMatchSelector = true
				break
			}
		}

		if !podMatchSelector {
			log.Debug(fmt.Sprintf("skip pod %s/%s. Pod not match any selector from list: %v.", pod.Namespace, pod.Name, modulePodSelectorList))
			continue
		}

		_, onCSINFSNode := csiNFSNodeNamesMap[pod.Spec.NodeName]
		// A Pod that does not require the label of the csi-controller nodes, which one of an older version does not,
		// could return to the same node.
		_, needsControllerNode := pod.Spec.NodeSelector[ControllerNodeLabelKey]
		if onCSINFSNode && (!needsControllerNode || ContainsNode(controllerNodes, pod.Spec.NodeName)) {
			log.Debug(fmt.Sprintf("pod %s/%s assigned to node %s that in csi-nfs nodes: %v.", pod.Namespace, pod.Name, pod.Spec.NodeName, csiNFSNodeNames))
			continue
		}

		if isPodMatchLabels(pod, CSIControllerLabel) {
			log.Debug(fmt.Sprintf("add pod %s/%s to csi-controller pods.", pod.Namespace, pod.Name))
			csiControllerPods = append(csiControllerPods, pod)
		} else {
			log.Info(fmt.Sprintf("remove pod %s/%s because it is assigned to node %s that not in csi-nfs nodes: %v.", pod.Namespace, pod.Name, pod.Spec.NodeName, csiNFSNodeNames))
			if err := cl.Delete(ctx, pod); err != nil {
				err = fmt.Errorf("[ReconcileModulePods] Failed delete pod %s/%s: %w", pod.Namespace, pod.Name, err)
				return err
			}
		}
	}

	if len(csiControllerPods) == 0 {
		log.Debug("successfully reconciled module pods.")
		return nil
	}

	csiControllerPodNames := []string{}
	for _, pod := range csiControllerPods {
		csiControllerPodNames = append(csiControllerPodNames, fmt.Sprintf("%s/%s on node %s", pod.Namespace, pod.Name, pod.Spec.NodeName))
	}
	log.Warn(fmt.Sprintf("found %d csi-controller pods on the nodes where csi-controller must not run.", len(csiControllerPods)))
	log.Info(fmt.Sprintf("csi-controller pods: %v", csiControllerPodNames))

	namespaceList := &corev1.NamespaceList{}
	err = clusterWideClient.List(ctx, namespaceList)
	if err != nil {
		err = fmt.Errorf("[ReconcileModulePods] Failed get namespaces: %w", err)
		return err
	}
	log.Debug(fmt.Sprintf("found %d namespaces.", len(namespaceList.Items)))

	nodesWithoutTLS, err := getNodesWithoutRequiredTLS(ctx, cl)
	if err != nil {
		return fmt.Errorf("[ReconcileModulePods] %w", err)
	}

	for _, pod := range csiControllerPods {
		csiControllerRemovable, err := IsCSIControllerRemovable(ctx, clusterWideClient, log, NFSStorageClassProvisioner, namespaceList, nodesWithoutTLS[pod.Spec.NodeName])
		if err != nil {
			err = fmt.Errorf("[ReconcileModulePods] Failed check if can remove csi-nfs controller node: %w", err)
			return err
		}
		if !csiControllerRemovable {
			continue
		}
		log.Warn(fmt.Sprintf("remove csi-controller pod %s/%s: csi-controller must not run on its node %s.", pod.Namespace, pod.Name, pod.Spec.NodeName))
		if err := cl.Delete(ctx, pod); err != nil {
			err = fmt.Errorf("[ReconcileModulePods] Failed remove csi-nfs controller pod %s/%s: %w", pod.Namespace, pod.Name, err)
			return err
		}
	}

	log.Debug("successfully reconciled module pods.")

	return nil
}

func isPodMatchLabels(pod *corev1.Pod, labelsMap map[string]string) bool {
	selector := labels.SelectorFromSet(labelsMap)
	return selector.Matches(labels.Set(pod.Labels))
}

// podVolumeUsesNFS reports whether a pod volume is served by the NFS CSI
// driver. The driver does not require attachment, so no VolumeAttachment
// records which node mounts a volume; the pod itself is the only evidence.
// A PVC counts when it was provisioned by the driver or is bound to a PV of
// the driver, which also covers statically provisioned volumes that carry no
// provisioner annotation. An inline CSI volume of the driver counts as well,
// and so does a generic ephemeral volume, through the claim Kubernetes
// creates for it under the name <pod>-<volume>.
func podVolumeUsesNFS(ctx context.Context, cl client.Reader, pod *corev1.Pod, volume *corev1.Volume) (bool, error) {
	var claimName string
	switch {
	case volume.CSI != nil:
		return volume.CSI.Driver == NFSStorageClassProvisioner, nil
	case volume.PersistentVolumeClaim != nil:
		claimName = volume.PersistentVolumeClaim.ClaimName
	case volume.Ephemeral != nil:
		claimName = pod.Name + "-" + volume.Name
	default:
		return false, nil
	}

	pvc := &corev1.PersistentVolumeClaim{}
	if err := cl.Get(ctx, client.ObjectKey{Namespace: pod.Namespace, Name: claimName}, pvc); err != nil {
		if volume.Ephemeral != nil && apierrors.IsNotFound(err) {
			// The claim of an ephemeral volume is created before the pod
			// starts; until then nothing is mounted on the node.
			return false, nil
		}
		return false, fmt.Errorf("[GetPodsMapWithNFSVolume] Failed get pvc %s/%s for pod %s/%s: %w", pod.Namespace, claimName, pod.Namespace, pod.Name, err)
	}
	usesNFS, err := claimUsesDriver(ctx, cl, pvc, NFSStorageClassProvisioner)
	if err != nil {
		return false, fmt.Errorf("[GetPodsMapWithNFSVolume] pod %s/%s: %w", pod.Namespace, pod.Name, err)
	}
	return usesNFS, nil
}

// claimUsesDriver reports whether the claim was provisioned by the driver or is bound to a PV of the driver.
func claimUsesDriver(ctx context.Context, cl client.Reader, pvc *corev1.PersistentVolumeClaim, driver string) (bool, error) {
	if pvc.Annotations["volume.kubernetes.io/storage-provisioner"] == driver {
		return true, nil
	}
	if pvc.Spec.VolumeName == "" {
		return false, nil
	}

	pv := &corev1.PersistentVolume{}
	if err := cl.Get(ctx, client.ObjectKey{Name: pvc.Spec.VolumeName}, pv); err != nil {
		return false, fmt.Errorf("failed to get pv %s of pvc %s/%s: %w", pvc.Spec.VolumeName, pvc.Namespace, pvc.Name, err)
	}
	return pv.Spec.CSI != nil && pv.Spec.CSI.Driver == driver, nil
}
