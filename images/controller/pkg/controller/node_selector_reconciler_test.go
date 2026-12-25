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

package controller_test

import (
	"context"

	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/deckhouse/csi-nfs/images/controller/pkg/controller"
	"github.com/deckhouse/sds-common-lib/logger"
)

var _ = Describe(controller.NodeSelectorReconcilerName, func() {
	var (
		ctx                 context.Context
		cl                  client.Client
		clusterWideCl       client.Reader
		log                 logger.Logger
		controllerNamespace string
		testNamespace       string
		nfsSCConfig         NFSStorageClassConfig

		nfsNodeSelectorKey = "storage.deckhouse.io/csi-nfs-node"
		provisionerNFS     = controller.NFSStorageClassProvisioner
		readOnlyFalse      = false
	)

	BeforeEach(func() {
		ctx = context.Background()
		log = logger.NewNop()

		controllerNamespace = "test-controller-ns"
		testNamespace = "test-namespace"

		cl = NewFakeClient()
		clusterWideCl = cl

		nfsSCConfig = NFSStorageClassConfig{
			Name:              "test-nfs-sc",
			Host:              "server",
			Share:             "/share",
			NFSVersion:        "4.1",
			MountMode:         "hard",
			ReadOnly:          readOnlyFalse,
			ReclaimPolicy:     string(corev1.PersistentVolumeReclaimDelete),
			VolumeBindingMode: string(storagev1.VolumeBindingWaitForFirstConsumer),
		}

		Expect(cl.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: controllerNamespace}})).To(Succeed())
		Expect(cl.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: testNamespace}})).To(Succeed())
	})

	Context("ReconcileNodeSelector() + ReconcileModulePods() Integration", func() {
		It("Scenario 1: NFSStorageClass is missing, some nodes have the csi-nfs label, also csi-nfs-node and csi-controller Pods -> all nodes have labels", func() {
			prepareNode(ctx, cl, "node-with-label", map[string]string{"kubernetes.io/os": "linux", nfsNodeSelectorKey: "", "test-label": "value"})
			prepareNode(ctx, cl, "node-without-label", nil)

			// prepare controller node
			prepareNode(ctx, cl, "controller-node", map[string]string{"kubernetes.io/os": "linux", nfsNodeSelectorKey: "", "test-label": "value"})
			makeNodeAsController(ctx, cl, "controller-node", controllerNamespace)

			// csi-nfs-node Pod on node-with-label
			prepareModulePod(ctx, cl, "csi-nfs-node-pod", controllerNamespace, "node-with-label", controller.CSINodeLabel)

			// csi-controller Pod on node-with-label
			prepareModulePod(ctx, cl, "csi-controller-pod", controllerNamespace, "node-with-label", controller.CSIControllerLabel)

			// ReconcileNodeSelector
			err := controller.ReconcileNodeSelector(ctx, cl, clusterWideCl, log, controllerNamespace)
			Expect(err).NotTo(HaveOccurred())

			checkNodeLabels(ctx, cl, "node-with-label", map[string]string{"kubernetes.io/os": "linux", "test-label": "value", "storage.deckhouse.io/csi-nfs-node": ""})
			checkNodeLabels(ctx, cl, "node-without-label", nil)
			checkNodeLabels(ctx, cl, "controller-node", map[string]string{"kubernetes.io/os": "linux", "test-label": "value", "storage.deckhouse.io/csi-nfs-node": ""})

			// ReconcileModulePods
			err = controller.ReconcileModulePods(ctx, cl, clusterWideCl, log, controllerNamespace, controller.NFSNodeSelector, controller.ModulePodSelectorList)
			Expect(err).NotTo(HaveOccurred())

			// Pods remain (nodes with kubernetes.io/os=linux keep the csi-nfs label via DefaultNodeSelector)
			checkRemainingPod(ctx, cl, controllerNamespace, "csi-nfs-node-pod", "node-with-label", controller.CSINodeLabel)
			checkRemainingPod(ctx, cl, controllerNamespace, "csi-controller-pod", "node-with-label", controller.CSIControllerLabel)
		})

		It("Scenario 2: NFSStorageClass exists without nodeSelector; csi-nfs label is added to linux nodes; csi-nfs-node pods remain", func() {
			nsc := generateNFSStorageClass(nfsSCConfig)
			Expect(cl.Create(ctx, nsc)).To(Succeed())

			prepareNode(ctx, cl, "node-without-label-1", map[string]string{"kubernetes.io/os": "linux", "test-label": "value"})
			prepareNode(ctx, cl, "node-without-label-2", nil)
			prepareNode(ctx, cl, "node-without-label-3", map[string]string{"kubernetes.io/os": "linux", "test-label": "value"})

			prepareModulePod(ctx, cl, "csi-nfs-node-1", controllerNamespace, "node-without-label-1", controller.CSINodeLabel)

			// ReconcileNodeSelector
			err := controller.ReconcileNodeSelector(ctx, cl, clusterWideCl, log, controllerNamespace)
			Expect(err).NotTo(HaveOccurred())

			checkNodeLabels(ctx, cl, "node-without-label-1", map[string]string{"kubernetes.io/os": "linux", "test-label": "value", nfsNodeSelectorKey: ""})
			checkNodeLabels(ctx, cl, "node-without-label-2", nil)
			checkNodeLabels(ctx, cl, "node-without-label-3", map[string]string{"kubernetes.io/os": "linux", "test-label": "value", nfsNodeSelectorKey: ""})

			// ReconcileModulePods
			err = controller.ReconcileModulePods(ctx, cl, clusterWideCl, log, controllerNamespace, controller.NFSNodeSelector, controller.ModulePodSelectorList)
			Expect(err).NotTo(HaveOccurred())

			// csi-nfs-node-1 Pod remains
			checkRemainingPod(ctx, cl, controllerNamespace, "csi-nfs-node-1", "node-without-label-1", controller.CSINodeLabel)
		})

		It("Scenario 3: NFSStorageClass with MatchLabels -> label added to matching nodes, csi-nfs pods removed from non-labeled", func() {
			nfsSCConfig.nodeSelector = metav1.LabelSelector{
				MatchLabels: map[string]string{"project": "test-1"},
			}
			nsc := generateNFSStorageClass(nfsSCConfig)
			Expect(cl.Create(ctx, nsc)).To(Succeed())

			prepareNode(ctx, cl, "matching-node-without-label-1", map[string]string{"project": "test-1", "test-label": "value"})
			prepareNode(ctx, cl, "non-matching-node-without-label-1", map[string]string{"project": "test-2"})

			prepareModulePod(ctx, cl, "csi-nfs-node-match", controllerNamespace, "matching-node-without-label-1", controller.CSINodeLabel)
			prepareModulePod(ctx, cl, "csi-nfs-node-nonmatch", controllerNamespace, "non-matching-node-without-label-1", controller.CSINodeLabel)

			err := controller.ReconcileNodeSelector(ctx, cl, clusterWideCl, log, controllerNamespace)
			Expect(err).NotTo(HaveOccurred())

			checkNodeLabels(ctx, cl, "matching-node-without-label-1", map[string]string{"project": "test-1", "test-label": "value", nfsNodeSelectorKey: ""})
			checkNodeLabels(ctx, cl, "non-matching-node-without-label-1", map[string]string{"project": "test-2"})

			// ReconcileModulePods
			err = controller.ReconcileModulePods(ctx, cl, clusterWideCl, log, controllerNamespace, controller.NFSNodeSelector, controller.ModulePodSelectorList)
			Expect(err).NotTo(HaveOccurred())

			// remains
			checkRemainingPod(ctx, cl, controllerNamespace, "csi-nfs-node-match", "matching-node-without-label-1", controller.CSINodeLabel)

			// removed
			checkRemovedPod(ctx, cl, controllerNamespace, "csi-nfs-node-nonmatch")
		})

		It("Scenario 4: NFSStorageClass with MatchExpressions -> label is added to matching nodes, csi-nfs pods removed on unlabeled", func() {
			nfsSCConfig.nodeSelector = metav1.LabelSelector{
				MatchExpressions: []metav1.LabelSelectorRequirement{
					{
						Key:      "project",
						Operator: metav1.LabelSelectorOpIn,
						Values:   []string{"test-1", "test-2"},
					},
				},
			}
			nsc := generateNFSStorageClass(nfsSCConfig)
			Expect(cl.Create(ctx, nsc)).To(Succeed())

			// matching vs. non-matching
			prepareNode(ctx, cl, "matching-node-without-label-4-1", map[string]string{"project": "test-1"})
			prepareNode(ctx, cl, "matching-node-without-label-4-2", map[string]string{"project": "test-2", "role": "something"})
			prepareNode(ctx, cl, "non-matching-node-with-label-4", map[string]string{"project": "test-3", nfsNodeSelectorKey: ""})

			// pods
			prepareModulePod(ctx, cl, "csi-nfs-node-4-match1", controllerNamespace, "matching-node-without-label-4-1", controller.CSINodeLabel)
			prepareModulePod(ctx, cl, "csi-nfs-node-4-match2", controllerNamespace, "matching-node-without-label-4-2", controller.CSINodeLabel)
			prepareModulePod(ctx, cl, "csi-nfs-node-4-nonmatch", controllerNamespace, "non-matching-node-with-label-4", controller.CSINodeLabel)

			err := controller.ReconcileNodeSelector(ctx, cl, clusterWideCl, log, controllerNamespace)
			Expect(err).NotTo(HaveOccurred())

			checkNodeLabels(ctx, cl, "matching-node-without-label-4-1", map[string]string{"project": "test-1", nfsNodeSelectorKey: ""})
			checkNodeLabels(ctx, cl, "matching-node-without-label-4-2", map[string]string{"project": "test-2", "role": "something", nfsNodeSelectorKey: ""})
			checkNodeLabels(ctx, cl, "non-matching-node-with-label-4", map[string]string{"project": "test-3"})

			err = controller.ReconcileModulePods(ctx, cl, clusterWideCl, log, controllerNamespace, controller.NFSNodeSelector, controller.ModulePodSelectorList)
			Expect(err).NotTo(HaveOccurred())

			// remain
			checkRemainingPod(ctx, cl, controllerNamespace, "csi-nfs-node-4-match1", "matching-node-without-label-4-1", controller.CSINodeLabel)
			checkRemainingPod(ctx, cl, controllerNamespace, "csi-nfs-node-4-match2", "matching-node-without-label-4-2", controller.CSINodeLabel)

			// removed
			checkRemovedPod(ctx, cl, controllerNamespace, "csi-nfs-node-4-nonmatch")
		})

		It("Scenario 5: NFSStorageClass with both MatchExpressions & MatchLabels -> label added to strictly matching nodes, csi-nfs pods removed otherwise", func() {
			nfsSCConfig.nodeSelector = metav1.LabelSelector{
				MatchLabels: map[string]string{"project": "test-1"},
				MatchExpressions: []metav1.LabelSelectorRequirement{
					{
						Key:      "role",
						Operator: metav1.LabelSelectorOpIn,
						Values:   []string{"nfs", "storage"},
					},
				},
			}
			nsc := generateNFSStorageClass(nfsSCConfig)
			Expect(cl.Create(ctx, nsc)).To(Succeed())

			// matching nodes
			prepareNode(ctx, cl, "matching-node-5a", map[string]string{"project": "test-1", "role": "nfs"})
			prepareNode(ctx, cl, "matching-node-5b-controller", map[string]string{"project": "test-1", "role": "storage"})
			// make node-5b-controller a controller node
			makeNodeAsController(ctx, cl, "matching-node-5b-controller", controllerNamespace)

			// partial match or mismatch
			prepareNode(ctx, cl, "non-match-node-5a", map[string]string{"project": "test-2", "role": "nfs", nfsNodeSelectorKey: ""})
			prepareNode(ctx, cl, "non-match-node-5b", map[string]string{"project": "test-1", "role": "worker"})

			// pods
			prepareModulePod(ctx, cl, "csi-nfs-node-5a-match", controllerNamespace, "matching-node-5a", controller.CSINodeLabel)
			prepareModulePod(ctx, cl, "csi-controller-5b-match", controllerNamespace, "matching-node-5b-controller", controller.CSIControllerLabel)
			prepareModulePod(ctx, cl, "csi-nfs-node-5a", controllerNamespace, "non-match-node-5a", controller.CSINodeLabel)
			prepareModulePod(ctx, cl, "csi-nfs-node-5b", controllerNamespace, "non-match-node-5b", controller.CSINodeLabel)

			err := controller.ReconcileNodeSelector(ctx, cl, clusterWideCl, log, controllerNamespace)
			Expect(err).NotTo(HaveOccurred())

			checkNodeLabels(ctx, cl, "matching-node-5a", map[string]string{"project": "test-1", "role": "nfs", nfsNodeSelectorKey: ""})
			checkNodeLabels(ctx, cl, "matching-node-5b-controller", map[string]string{"project": "test-1", "role": "storage", nfsNodeSelectorKey: ""})
			checkNodeLabels(ctx, cl, "non-match-node-5a", map[string]string{"project": "test-2", "role": "nfs"})
			checkNodeLabels(ctx, cl, "non-match-node-5b", map[string]string{"project": "test-1", "role": "worker"})

			err = controller.ReconcileModulePods(ctx, cl, clusterWideCl, log, controllerNamespace, controller.NFSNodeSelector, controller.ModulePodSelectorList)
			Expect(err).NotTo(HaveOccurred())

			// remains
			checkRemainingPod(ctx, cl, controllerNamespace, "csi-nfs-node-5a-match", "matching-node-5a", controller.CSINodeLabel)
			checkRemainingPod(ctx, cl, controllerNamespace, "csi-controller-5b-match", "matching-node-5b-controller", controller.CSIControllerLabel)

			// removed
			checkRemovedPod(ctx, cl, controllerNamespace, "csi-nfs-node-5a")
			checkRemovedPod(ctx, cl, controllerNamespace, "csi-nfs-node-5b")
		})

		It("Scenario 6: Several NFSStorageClasses exist; one with MatchLabels, one with MatchExpressions, one without selector -> label added to all nodes with Linux OS, csi-nfs pods removed from non-matching", func() {
			// SC #1
			nfsSCConfig1 := nfsSCConfig
			nfsSCConfig1.Name = "test-nfs-sc-1"
			nfsSCConfig1.nodeSelector = metav1.LabelSelector{
				MatchLabels: map[string]string{"project": "test-1"},
			}
			nsc1 := generateNFSStorageClass(nfsSCConfig1)
			Expect(cl.Create(ctx, nsc1)).To(Succeed())

			// SC #2
			nfsSCConfig2 := nfsSCConfig
			nfsSCConfig2.Name = "test-nfs-sc-2"
			nfsSCConfig2.nodeSelector = metav1.LabelSelector{
				MatchLabels: map[string]string{"project": "test-2"},
			}
			nsc2 := generateNFSStorageClass(nfsSCConfig2)
			Expect(cl.Create(ctx, nsc2)).To(Succeed())

			// SC #3 no selector
			nfsSCConfig3 := nfsSCConfig
			nfsSCConfig3.Name = "test-nfs-sc-3"
			nsc3 := generateNFSStorageClass(nfsSCConfig3)
			Expect(cl.Create(ctx, nsc3)).To(Succeed())

			// Nodes
			prepareNode(ctx, cl, "matching-node-6-1", map[string]string{"kubernetes.io/os": "linux", "project": "test-1"})
			prepareNode(ctx, cl, "matching-node-6-2", map[string]string{"kubernetes.io/os": "linux", "project": "test-2"})
			prepareNode(ctx, cl, "matching-node-6-3", map[string]string{"kubernetes.io/os": "linux"})
			prepareNode(ctx, cl, "non-matching-node-6", map[string]string{"project": "test-3"})

			// Pods
			prepareModulePod(ctx, cl, "csi-nfs-node-6-match1", controllerNamespace, "matching-node-6-1", controller.CSINodeLabel)
			prepareModulePod(ctx, cl, "csi-nfs-node-6-match2", controllerNamespace, "matching-node-6-2", controller.CSINodeLabel)
			prepareModulePod(ctx, cl, "csi-nfs-node-6-match3", controllerNamespace, "matching-node-6-3", controller.CSINodeLabel)
			prepareModulePod(ctx, cl, "csi-nfs-node-6-nonmatch", controllerNamespace, "non-matching-node-6", controller.CSINodeLabel)

			err := controller.ReconcileNodeSelector(ctx, cl, clusterWideCl, log, controllerNamespace)
			Expect(err).NotTo(HaveOccurred())

			checkNodeLabels(ctx, cl, "matching-node-6-1", map[string]string{"kubernetes.io/os": "linux", "project": "test-1", nfsNodeSelectorKey: ""})
			checkNodeLabels(ctx, cl, "matching-node-6-2", map[string]string{"kubernetes.io/os": "linux", "project": "test-2", nfsNodeSelectorKey: ""})
			checkNodeLabels(ctx, cl, "matching-node-6-3", map[string]string{"kubernetes.io/os": "linux", nfsNodeSelectorKey: ""})
			checkNodeLabels(ctx, cl, "non-matching-node-6", map[string]string{"project": "test-3"})

			err = controller.ReconcileModulePods(ctx, cl, clusterWideCl, log, controllerNamespace, controller.NFSNodeSelector, controller.ModulePodSelectorList)
			Expect(err).NotTo(HaveOccurred())

			// remain
			checkRemainingPod(ctx, cl, controllerNamespace, "csi-nfs-node-6-match1", "matching-node-6-1", controller.CSINodeLabel)
			checkRemainingPod(ctx, cl, controllerNamespace, "csi-nfs-node-6-match2", "matching-node-6-2", controller.CSINodeLabel)
			checkRemainingPod(ctx, cl, controllerNamespace, "csi-nfs-node-6-match3", "matching-node-6-3", controller.CSINodeLabel)

			// removed
			checkRemovedPod(ctx, cl, controllerNamespace, "csi-nfs-node-6-nonmatch")
		})

		It("Scenario 7: Some nodes have csi-nfs label, some do not -> label removed from nodes that do not match any selector, csi-nfs pods removed if node unlabeled", func() {
			// create SC #1
			nfsSCConfig7a := nfsSCConfig
			nfsSCConfig7a.Name = "test-nfs-sc-7a"
			nfsSCConfig7a.nodeSelector = metav1.LabelSelector{
				MatchLabels: map[string]string{"project": "test-1"},
			}
			nsc7a := generateNFSStorageClass(nfsSCConfig7a)
			Expect(cl.Create(ctx, nsc7a)).To(Succeed())

			// create SC #2
			nfsSCConfig7b := nfsSCConfig
			nfsSCConfig7b.Name = "test-nfs-sc-7b"
			nfsSCConfig7b.nodeSelector = metav1.LabelSelector{
				MatchLabels: map[string]string{"project": "test-2"},
			}
			nsc7b := generateNFSStorageClass(nfsSCConfig7b)
			Expect(cl.Create(ctx, nsc7b)).To(Succeed())

			// csi-nfs-labeled nodes, some matching, some not
			prepareNode(ctx, cl, "matching-node-with-label-7-1", map[string]string{"project": "test-1", "role": "nfs", nfsNodeSelectorKey: ""})
			prepareNode(ctx, cl, "matching-node-with-label-7-2", map[string]string{"project": "test-2", nfsNodeSelectorKey: ""})

			prepareNode(ctx, cl, "non-matching-node-with-label-7-1", map[string]string{"project": "test-3", "test-label": "value", nfsNodeSelectorKey: ""})
			prepareNode(ctx, cl, "non-matching-node-with-label-7-2", map[string]string{"role": "dev", "test-label": "value", nfsNodeSelectorKey: ""})

			// unlabeled nodes, some match, some not
			prepareNode(ctx, cl, "matching-node-without-label-7-1", map[string]string{"project": "test-1", "test-label": "value"})
			prepareNode(ctx, cl, "matching-node-without-label-7-2", map[string]string{"project": "test-2", "test-label": "value"})

			prepareNode(ctx, cl, "non-matching-node-without-label-7-1", map[string]string{"project": "test-3", "test-label": "value"})
			prepareNode(ctx, cl, "non-matching-node-without-label-7-2", map[string]string{"role": "dev", "test-label": "value"})

			// csi-nfs-node pods on some labeled nodes
			prepareModulePod(ctx, cl, "csi-nfs-node-7-1a", controllerNamespace, "matching-node-with-label-7-1", controller.CSINodeLabel)
			prepareModulePod(ctx, cl, "csi-nfs-node-7-1b", controllerNamespace, "non-matching-node-with-label-7-1", controller.CSINodeLabel)

			err := controller.ReconcileNodeSelector(ctx, cl, clusterWideCl, log, controllerNamespace)
			Expect(err).NotTo(HaveOccurred())

			checkNodeLabels(ctx, cl, "matching-node-with-label-7-1", map[string]string{"project": "test-1", "role": "nfs", nfsNodeSelectorKey: ""})
			checkNodeLabels(ctx, cl, "matching-node-with-label-7-2", map[string]string{"project": "test-2", nfsNodeSelectorKey: ""})

			checkNodeLabels(ctx, cl, "non-matching-node-with-label-7-1", map[string]string{"project": "test-3", "test-label": "value"})
			checkNodeLabels(ctx, cl, "non-matching-node-with-label-7-2", map[string]string{"role": "dev", "test-label": "value"})

			checkNodeLabels(ctx, cl, "matching-node-without-label-7-1", map[string]string{"project": "test-1", "test-label": "value", nfsNodeSelectorKey: ""})
			checkNodeLabels(ctx, cl, "matching-node-without-label-7-2", map[string]string{"project": "test-2", "test-label": "value", nfsNodeSelectorKey: ""})

			checkNodeLabels(ctx, cl, "non-matching-node-without-label-7-1", map[string]string{"project": "test-3", "test-label": "value"})
			checkNodeLabels(ctx, cl, "non-matching-node-without-label-7-2", map[string]string{"role": "dev", "test-label": "value"})

			// ReconcileModulePods
			err = controller.ReconcileModulePods(ctx, cl, clusterWideCl, log, controllerNamespace, controller.NFSNodeSelector, controller.ModulePodSelectorList)
			Expect(err).NotTo(HaveOccurred())

			// csi-nfs-node-7-1a on matching => remains
			checkRemainingPod(ctx, cl, controllerNamespace, "csi-nfs-node-7-1a", "matching-node-with-label-7-1", controller.CSINodeLabel)

			// csi-nfs-node-7-1b on non-matching => removed
			checkRemovedPod(ctx, cl, controllerNamespace, "csi-nfs-node-7-1b")
		})

		It("Scenario 9.1: Controller node has pending VolumeSnapshot and csi-controller Pod -> label NOT removed, Pods remain", func() {
			// 1) Create NFSStorageClass with new nodeSelector that the controller node does not match
			nfsSCConfig.nodeSelector = metav1.LabelSelector{
				MatchLabels: map[string]string{"project": "test-9a"},
			}
			nsc := generateNFSStorageClass(nfsSCConfig)
			Expect(cl.Create(ctx, nsc)).To(Succeed())

			// 2) Create controller node with label, but does NOT match the new selector
			prepareNode(ctx, cl, "controller-node-9a", map[string]string{"project": "something-else", nfsNodeSelectorKey: ""})
			makeNodeAsController(ctx, cl, "controller-node-9a", controllerNamespace)

			// 3) Create a csi-controller Pod on that node
			prepareModulePod(ctx, cl, "csi-controller-9a", controllerNamespace, "controller-node-9a", controller.CSIControllerLabel)

			// 4) Create a csi-nfs-node Pod on that node as well
			prepareModulePod(ctx, cl, "csi-nfs-node-9a", controllerNamespace, "controller-node-9a", controller.CSINodeLabel)

			// 5) Create a pending VolumeSnapshot (not ReadyToUse) to block removal
			prepareVolumeSnapshot(ctx, cl, testNamespace, "vs-9a", provisionerNFS, ptr.To(false))

			// 6) ReconcileNodeSelector -> tries to remove label from controller-node-9a, but pending snapshot => cannot remove
			err := controller.ReconcileNodeSelector(ctx, cl, clusterWideCl, log, controllerNamespace)
			Expect(err).NotTo(HaveOccurred())

			// label should still exist
			checkNodeLabels(ctx, cl, "controller-node-9a", map[string]string{"project": "something-else", nfsNodeSelectorKey: ""})

			// 7) ReconcileModulePods -> because label remains, csi-controller & csi-nfs-node pods remain
			err = controller.ReconcileModulePods(ctx, cl, clusterWideCl, log, controllerNamespace, controller.NFSNodeSelector, controller.ModulePodSelectorList)
			Expect(err).NotTo(HaveOccurred())

			// csi-controller-9a remains
			checkRemainingPod(ctx, cl, controllerNamespace, "csi-controller-9a", "controller-node-9a", controller.CSIControllerLabel)

			// csi-nfs-node-9a remains
			checkRemainingPod(ctx, cl, controllerNamespace, "csi-nfs-node-9a", "controller-node-9a", controller.CSINodeLabel)
		})

		It("Scenario 9.2: Controller node has pending VolumeSnapshot but NO csi-controller Pod -> label removed, csi-nfs-node Pod on that node is removed", func() {
			// 1) Create NFSStorageClass so node does NOT match
			nfsSCConfig.nodeSelector = metav1.LabelSelector{
				MatchLabels: map[string]string{"project": "test-9b"},
			}
			nsc := generateNFSStorageClass(nfsSCConfig)
			Expect(cl.Create(ctx, nsc)).To(Succeed())

			// 2) Controller node has label, no csi-controller pod
			prepareNode(ctx, cl, "controller-node-9b", map[string]string{"project": "something-else", nfsNodeSelectorKey: ""})
			makeNodeAsController(ctx, cl, "controller-node-9b", controllerNamespace)

			// 3) Place a csi-nfs-node Pod on that node
			prepareModulePod(ctx, cl, "csi-nfs-node-9b", controllerNamespace, "controller-node-9b", controller.CSINodeLabel)

			// 4) Create a pending VolumeSnapshot
			prepareVolumeSnapshot(ctx, cl, testNamespace, "vs-9b", provisionerNFS, ptr.To(false))

			// NO csi-controller Pod => the logic says if there's no csi-controller pod to remove, the node is removable
			err := controller.ReconcileNodeSelector(ctx, cl, clusterWideCl, log, controllerNamespace)
			Expect(err).NotTo(HaveOccurred())

			// label is removed
			checkNodeLabels(ctx, cl, "controller-node-9b", map[string]string{"project": "something-else"})

			// ReconcileModulePods -> csi-nfs-node on unlabeled node => removed
			err = controller.ReconcileModulePods(ctx, cl, clusterWideCl, log, controllerNamespace, controller.NFSNodeSelector, controller.ModulePodSelectorList)
			Expect(err).NotTo(HaveOccurred())

			checkRemovedPod(ctx, cl, controllerNamespace, "csi-nfs-node-9b")
		})

		It("Scenario 9.3: Controller node has no pending resources, csi-controller Pod -> label is removed, Pod is removed", func() {
			// 1) NFSStorageClass so node doesn't match
			nfsSCConfig.nodeSelector = metav1.LabelSelector{
				MatchLabels: map[string]string{"project": "test-9c"},
			}
			nsc := generateNFSStorageClass(nfsSCConfig)
			Expect(cl.Create(ctx, nsc)).To(Succeed())

			// 2) Node has label, csi-controller Pod
			prepareNode(ctx, cl, "controller-node-9c", map[string]string{"project": "other", nfsNodeSelectorKey: ""})
			makeNodeAsController(ctx, cl, "controller-node-9c", controllerNamespace)
			prepareModulePod(ctx, cl, "csi-controller-9c", controllerNamespace, "controller-node-9c", controller.CSIControllerLabel)

			// 3) Create ready to use snapshot
			prepareVolumeSnapshot(ctx, cl, testNamespace, "vs-9c", provisionerNFS, ptr.To(true))

			// 4) No pending PVC or snapshots => removable
			err := controller.ReconcileNodeSelector(ctx, cl, clusterWideCl, log, controllerNamespace)
			Expect(err).NotTo(HaveOccurred())

			// label removed
			checkNodeLabels(ctx, cl, "controller-node-9c", map[string]string{"project": "other"})

			// ReconcileModulePods => csi-controller Pod removed
			err = controller.ReconcileModulePods(ctx, cl, clusterWideCl, log, controllerNamespace, controller.NFSNodeSelector, controller.ModulePodSelectorList)
			Expect(err).NotTo(HaveOccurred())

			checkRemovedPod(ctx, cl, controllerNamespace, "csi-controller-9c")
		})

		It("Scenario 9.4: Controller node has pending PVC and csi-controller Pod -> label NOT removed, pods remain", func() {
			// 1) nodeSelector not matched
			nfsSCConfig.nodeSelector = metav1.LabelSelector{
				MatchLabels: map[string]string{"project": "test-9d"},
			}
			nsc := generateNFSStorageClass(nfsSCConfig)
			Expect(cl.Create(ctx, nsc)).To(Succeed())

			// 2) Node + csi-controller Pod
			prepareNode(ctx, cl, "controller-node-9d", map[string]string{"project": "other", nfsNodeSelectorKey: ""})
			makeNodeAsController(ctx, cl, "controller-node-9d", controllerNamespace)
			prepareModulePod(ctx, cl, "csi-controller-9d", controllerNamespace, "controller-node-9d", controller.CSIControllerLabel)

			// 3) Create a pending PVC
			preparePVC(ctx, cl, testNamespace, "pvc-9d", provisionerNFS, corev1.ClaimPending)

			// ReconcileNodeSelector => attempt remove label => sees pending PVC => keep label
			err := controller.ReconcileNodeSelector(ctx, cl, clusterWideCl, log, controllerNamespace)
			Expect(err).NotTo(HaveOccurred())

			// label remains
			checkNodeLabels(ctx, cl, "controller-node-9d", map[string]string{"project": "other", nfsNodeSelectorKey: ""})

			// ReconcileModulePods => csi-controller Pod remains
			err = controller.ReconcileModulePods(ctx, cl, clusterWideCl, log, controllerNamespace, controller.NFSNodeSelector, controller.ModulePodSelectorList)
			Expect(err).NotTo(HaveOccurred())

			checkRemainingPod(ctx, cl, controllerNamespace, "csi-controller-9d", "controller-node-9d", controller.CSIControllerLabel)
		})

		It("Scenario 9.5: Controller node has pending PVC but NO csi-controller Pod -> label removed, csi-nfs-node Pod also removed if present", func() {
			// 1) nodeSelector not matched
			nfsSCConfig.nodeSelector = metav1.LabelSelector{
				MatchLabels: map[string]string{"project": "test-9e"},
			}
			nsc := generateNFSStorageClass(nfsSCConfig)
			Expect(cl.Create(ctx, nsc)).To(Succeed())

			// 2) Node with label but no csi-controller Pod
			prepareNode(ctx, cl, "controller-node-9e", map[string]string{"project": "other", nfsNodeSelectorKey: ""})
			makeNodeAsController(ctx, cl, "controller-node-9e", controllerNamespace)
			// Instead create a csi-nfs-node Pod
			prepareModulePod(ctx, cl, "csi-nfs-node-9e", controllerNamespace, "controller-node-9e", controller.CSINodeLabel)

			// 3) Pending PVC
			preparePVC(ctx, cl, testNamespace, "pvc-9e", provisionerNFS, corev1.ClaimPending)

			// ReconcileNodeSelector => no csi-controller Pod to remove => node is considered removable => label removed
			err := controller.ReconcileNodeSelector(ctx, cl, clusterWideCl, log, controllerNamespace)
			Expect(err).NotTo(HaveOccurred())

			checkNodeLabels(ctx, cl, "controller-node-9e", map[string]string{"project": "other"})

			// ReconcileModulePods => csi-nfs-node-9e on unlabeled node => removed
			err = controller.ReconcileModulePods(ctx, cl, clusterWideCl, log, controllerNamespace, controller.NFSNodeSelector, controller.ModulePodSelectorList)
			Expect(err).NotTo(HaveOccurred())

			checkRemovedPod(ctx, cl, controllerNamespace, "csi-nfs-node-9e")
		})

		Context("Scenario 11: csi-controller runs on a node that cannot serve RPC-with-TLS", func() {
			const (
				noTLSNode = "no-tls-node"
				tlsNode   = "tls-node"
			)

			// reconcile returns whether the csi-nfs label and csi-controller are still on the node.
			reconcile := func() (served, controllerStays bool) {
				GinkgoHelper()
				Expect(controller.ReconcileNodeSelector(ctx, cl, clusterWideCl, log, controllerNamespace)).To(Succeed())
				Expect(controller.ReconcileControllerNodes(ctx, cl, clusterWideCl, log, controllerNamespace)).To(Succeed())
				Expect(controller.ReconcileModulePods(ctx, cl, clusterWideCl, log, controllerNamespace, controller.NFSNodeSelector, controller.ModulePodSelectorList)).To(Succeed())
				node := &corev1.Node{}
				Expect(cl.Get(ctx, client.ObjectKey{Name: noTLSNode}, node)).To(Succeed())
				_, served = node.Labels[nfsNodeSelectorKey]
				err := cl.Get(ctx, client.ObjectKey{Namespace: controllerNamespace, Name: "csi-controller"}, &corev1.Pod{})
				Expect(client.IgnoreNotFound(err)).To(Succeed())
				return served, err == nil
			}
			expectResult := func(wantServed, wantController bool) {
				GinkgoHelper()
				served, controllerStays := reconcile()
				Expect(served).To(Equal(wantServed), "the csi-nfs label")
				Expect(controllerStays).To(Equal(wantController), "csi-controller")
			}
			// controllerNodes returns the nodes where csi-controller can be scheduled.
			controllerNodes := func() []string {
				GinkgoHelper()
				nodes := &corev1.NodeList{}
				Expect(cl.List(ctx, nodes, client.MatchingLabels{controller.ControllerNodeLabelKey: ""})).To(Succeed())
				names := []string{}
				for _, node := range nodes.Items {
					names = append(names, node.Name)
				}
				return names
			}
			createClass := func(name string, tls bool) {
				GinkgoHelper()
				nfsSCConfig.Name = name
				nfsSCConfig.tls = tls
				Expect(cl.Create(ctx, generateNFSStorageClass(nfsSCConfig))).To(Succeed())
			}
			updateNode := func(name string, change func(*corev1.Node)) {
				GinkgoHelper()
				node := &corev1.Node{}
				Expect(cl.Get(ctx, client.ObjectKey{Name: name}, node)).To(Succeed())
				change(node)
				Expect(cl.Update(ctx, node)).To(Succeed())
			}
			setReady := func(name string, status corev1.ConditionStatus) {
				GinkgoHelper()
				node := &corev1.Node{}
				Expect(cl.Get(ctx, client.ObjectKey{Name: name}, node)).To(Succeed())
				node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: status}}
				Expect(cl.Status().Update(ctx, node)).To(Succeed())
			}
			createSnapshot := func(volumeName string, mountOptions ...string) {
				GinkgoHelper()
				pvc := generatePVC(testNamespace, "pvc", provisionerNFS, corev1.ClaimPending)
				if volumeName != "" {
					pvc.Spec.VolumeName = volumeName
					pvc.Status.Phase = corev1.ClaimBound
					Expect(cl.Create(ctx, &corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{Name: volumeName},
						Spec: corev1.PersistentVolumeSpec{
							MountOptions:           mountOptions,
							PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: provisionerNFS}},
						},
					})).To(Succeed())
				}
				Expect(cl.Create(ctx, pvc)).To(Succeed())
				Expect(cl.Create(ctx, &snapshotv1.VolumeSnapshot{
					ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "snapshot"},
					Spec:       snapshotv1.VolumeSnapshotSpec{Source: snapshotv1.VolumeSnapshotSource{PersistentVolumeClaimName: ptr.To("pvc")}},
				})).To(Succeed())
			}

			BeforeEach(func() {
				prepareNode(ctx, cl, noTLSNode, map[string]string{
					"kubernetes.io/os": "linux", nfsNodeSelectorKey: "", controller.ControllerNodeLabelKey: "",
					"storage.deckhouse.io/tls-handshake": "unsupported",
				})
				prepareNode(ctx, cl, tlsNode, map[string]string{"kubernetes.io/os": "linux"})
				setReady(noTLSNode, corev1.ConditionTrue)
				setReady(tlsNode, corev1.ConditionTrue)
				makeNodeAsController(ctx, cl, noTLSNode, controllerNamespace)
				pod := generateModulePod("csi-controller", controllerNamespace, noTLSNode, controller.CSIControllerLabel)
				pod.Spec.Tolerations = []corev1.Toleration{{Key: "tolerated", Operator: corev1.TolerationOpExists}}
				pod.Spec.NodeSelector = map[string]string{nfsNodeSelectorKey: "", controller.ControllerNodeLabelKey: ""}
				Expect(cl.Create(ctx, pod)).To(Succeed())
			})

			It("only classes with TLS, a pending PVC -> csi-controller leaves the node", func() {
				createClass("tls", true)
				preparePVC(ctx, cl, testNamespace, "pvc", provisionerNFS, corev1.ClaimPending)
				expectResult(false, false)
				Expect(controllerNodes()).To(ConsistOf(tlsNode))
			})

			It("the pod is left on a node without the label, a pending PVC -> the pod is removed", func() {
				createClass("tls", true)
				preparePVC(ctx, cl, testNamespace, "pvc", provisionerNFS, corev1.ClaimPending)
				updateNode(noTLSNode, func(node *corev1.Node) { delete(node.Labels, nfsNodeSelectorKey) })
				expectResult(false, false)
			})

			It("a class with TLS and a class without it -> only csi-controller leaves the node", func() {
				createClass("tls", true)
				createClass("plain", false)
				prepareModulePod(ctx, cl, "csi-nfs-node", controllerNamespace, noTLSNode, controller.CSINodeLabel)
				preparePodWithPVC(ctx, cl, testNamespace, "user-pod", noTLSNode, "plain-pvc", provisionerNFS)
				preparePVC(ctx, cl, testNamespace, "pvc", provisionerNFS, corev1.ClaimPending)
				expectResult(true, false)
				Expect(controllerNodes()).To(ConsistOf(tlsNode))
				checkRemainingPod(ctx, cl, controllerNamespace, "csi-nfs-node", noTLSNode, controller.CSINodeLabel)
			})

			It("a pod with a volume keeps the csi-nfs label on the node, but not csi-controller", func() {
				createClass("tls", true)
				preparePodWithPVC(ctx, cl, testNamespace, "user-pod", noTLSNode, "plain-pvc", provisionerNFS)
				expectResult(true, false)
			})

			It("the class with TLS is deleted -> csi-controller may run on the node again", func() {
				createClass("plain", false)
				createClass("tls", true)
				expectResult(true, false)
				Expect(controllerNodes()).To(ConsistOf(tlsNode))
				Expect(cl.Delete(ctx, generateNFSStorageClass(nfsSCConfig))).To(Succeed())
				reconcile()
				Expect(controllerNodes()).To(ConsistOf(tlsNode, noTLSNode))
			})

			DescribeTable("no node with RPC-with-TLS can take csi-controller -> it stays, and leaves when there is one",
				func(breakNode, repairNode func()) {
					createClass("tls", true)
					createClass("plain", false)
					breakNode()
					for range 2 {
						expectResult(true, true)
						Expect(controllerNodes()).To(ContainElement(noTLSNode))
					}
					repairNode()
					expectResult(true, false)
					Expect(controllerNodes()).To(ConsistOf(tlsNode))
				},
				Entry("labeled too",
					func() {
						updateNode(tlsNode, func(n *corev1.Node) { n.Labels["storage.deckhouse.io/tls-handshake"] = "unsupported" })
					},
					func() {
						updateNode(tlsNode, func(n *corev1.Node) { delete(n.Labels, "storage.deckhouse.io/tls-handshake") })
					}),
				Entry("not Ready",
					func() { setReady(tlsNode, corev1.ConditionUnknown) },
					func() { setReady(tlsNode, corev1.ConditionTrue) }),
				Entry("tainted",
					func() {
						updateNode(tlsNode, func(n *corev1.Node) {
							n.Spec.Taints = []corev1.Taint{{Key: "other", Effect: corev1.TaintEffectNoSchedule}}
						})
					},
					func() {
						updateNode(tlsNode, func(n *corev1.Node) {
							n.Spec.Taints = []corev1.Taint{
								{Key: "tolerated", Effect: corev1.TaintEffectNoSchedule},
								{Key: "other", Effect: corev1.TaintEffectPreferNoSchedule},
							}
						})
					}),
				Entry("cordoned",
					func() { updateNode(tlsNode, func(n *corev1.Node) { n.Spec.Unschedulable = true }) },
					func() { updateNode(tlsNode, func(n *corev1.Node) { n.Spec.Unschedulable = false }) }),
			)

			DescribeTable("a second node with RPC-with-TLS cannot take csi-controller now",
				func(labeled bool, change func(*corev1.Node)) {
					createClass("tls", true)
					createClass("plain", false)
					prepareNode(ctx, cl, "second", map[string]string{"kubernetes.io/os": "linux"})
					setReady("second", corev1.ConditionTrue)
					updateNode("second", change)
					expectResult(true, false)
					want := []string{tlsNode}
					if labeled {
						want = append(want, "second")
					}
					Expect(controllerNodes()).To(ConsistOf(want))
				},
				Entry("a taint of the node -> no label, so that csi-controller has one replica", false, func(n *corev1.Node) {
					n.Spec.Taints = []corev1.Taint{{Key: "other", Effect: corev1.TaintEffectNoSchedule}}
				}),
				Entry("cordoned for a while -> the label stays", true, func(n *corev1.Node) {
					n.Spec.Unschedulable = true
					n.Spec.Taints = []corev1.Taint{{Key: corev1.TaintNodeUnschedulable, Effect: corev1.TaintEffectNoSchedule}}
				}),
			)

			It("the only node with RPC-with-TLS has a taint of its own -> only the other node is labeled", func() {
				createClass("tls", true)
				createClass("plain", false)
				updateNode(tlsNode, func(n *corev1.Node) {
					n.Spec.Taints = []corev1.Taint{{Key: "other", Effect: corev1.TaintEffectNoSchedule}}
				})
				expectResult(true, true)
				Expect(controllerNodes()).To(ConsistOf(noTLSNode))
			})

			It("the pod of an older version does not require the label -> it is not deleted over and over", func() {
				createClass("tls", true)
				createClass("plain", false)
				Expect(cl.Delete(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: controllerNamespace, Name: "csi-controller"}})).To(Succeed())
				prepareModulePod(ctx, cl, "csi-controller", controllerNamespace, noTLSNode, controller.CSIControllerLabel)
				expectResult(true, true)
			})

			It("a class without TLS that selects other nodes, a pending PVC -> csi-controller leaves the node", func() {
				createClass("tls", true)
				nfsSCConfig.nodeSelector = metav1.LabelSelector{MatchLabels: map[string]string{"project": "other"}}
				createClass("plain", false)
				preparePVC(ctx, cl, testNamespace, "pvc", provisionerNFS, corev1.ClaimPending)
				expectResult(false, false)
			})

			It("only classes without TLS -> the label of the node changes nothing", func() {
				createClass("plain", false)
				expectResult(true, true)
				Expect(controllerNodes()).To(ConsistOf(tlsNode, noTLSNode))
			})

			It("a snapshot of a volume without TLS is being taken -> csi-controller stays until it is ready", func() {
				createClass("tls", true)
				createClass("plain", false)
				createSnapshot("pv", "nfsvers=4.2")
				expectResult(true, true)
				Expect(controllerNodes()).To(ConsistOf(tlsNode, noTLSNode))
				snapshot := &snapshotv1.VolumeSnapshot{}
				Expect(cl.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: "snapshot"}, snapshot)).To(Succeed())
				snapshot.Status = &snapshotv1.VolumeSnapshotStatus{ReadyToUse: ptr.To(true)}
				Expect(cl.Update(ctx, snapshot)).To(Succeed())
				expectResult(true, false)
			})

			It("a snapshot of a static volume without TLS is being taken -> csi-controller stays", func() {
				createClass("tls", true)
				createClass("plain", false)
				createSnapshot("pv")
				pvc := &corev1.PersistentVolumeClaim{}
				Expect(cl.Get(ctx, client.ObjectKey{Namespace: testNamespace, Name: "pvc"}, pvc)).To(Succeed())
				pvc.Annotations = nil
				Expect(cl.Update(ctx, pvc)).To(Succeed())
				expectResult(true, true)
			})

			It("the source of a snapshot does not exist -> csi-controller leaves", func() {
				createClass("tls", true)
				createClass("plain", false)
				createSnapshot("")
				Expect(cl.Delete(ctx, generatePVC(testNamespace, "pvc", provisionerNFS, corev1.ClaimPending))).To(Succeed())
				expectResult(true, false)
			})

			DescribeTable("a snapshot that cannot be taken on the node -> csi-controller leaves",
				func(volumeName string, mountOptions ...string) {
					createClass("tls", true)
					createClass("plain", false)
					createSnapshot(volumeName, mountOptions...)
					expectResult(true, false)
				},
				Entry("of a volume with TLS", "pv", "nfsvers=4.2", "xprtsec=tls"),
				Entry("of a volume with mTLS", "pv", "xprtsec=mtls"),
				Entry("of a volume that is not created yet", ""),
			)
		})

		It("Scenario 10: Node not matching selector, not the controller, but has a pod with NFS PVC -> do not remove label, csi-nfs-node remains", func() {
			nfsSCConfig.nodeSelector = metav1.LabelSelector{
				MatchLabels: map[string]string{"project": "test-10"},
			}
			nsc := generateNFSStorageClass(nfsSCConfig)
			Expect(cl.Create(ctx, nsc)).To(Succeed())

			// node that won't match new selector, but label must remain due to user pod w/ NFS
			prepareNode(ctx, cl, "non-matching-node-10", map[string]string{"project": "other", nfsNodeSelectorKey: ""})

			// user pod with NFS PVC => block label removal
			preparePodWithPVC(ctx, cl, testNamespace, "user-pod-10", "non-matching-node-10", "pvc-10", provisionerNFS)

			// also csi-nfs-node Pod
			prepareModulePod(ctx, cl, "csi-nfs-node-10", controllerNamespace, "non-matching-node-10", controller.CSINodeLabel)

			err := controller.ReconcileNodeSelector(ctx, cl, clusterWideCl, log, controllerNamespace)
			Expect(err).NotTo(HaveOccurred())

			// label remains
			checkNodeLabels(ctx, cl, "non-matching-node-10", map[string]string{"project": "other", nfsNodeSelectorKey: ""})

			// ReconcileModulePods => csi-nfs-node remains
			err = controller.ReconcileModulePods(ctx, cl, clusterWideCl, log, controllerNamespace, controller.NFSNodeSelector, controller.ModulePodSelectorList)
			Expect(err).NotTo(HaveOccurred())

			checkRemainingPod(ctx, cl, controllerNamespace, "csi-nfs-node-10", "non-matching-node-10", controller.CSINodeLabel)
		})

	})

	Context("ReconcileNFSv3Labels()", func() {
		const v3Label = "storage.deckhouse.io/csi-nfs-v3"

		It("labels exactly the csi-nfs nodes while NFSv3 support is enabled", func() {
			prepareNode(ctx, cl, "nfs-node", map[string]string{nfsNodeSelectorKey: ""})
			prepareNode(ctx, cl, "other-node", map[string]string{"project": "other"})
			prepareNode(ctx, cl, "former-nfs-node", map[string]string{"project": "other", v3Label: ""})

			Expect(controller.ReconcileNFSv3Labels(ctx, cl, clusterWideCl, log, true)).To(Succeed())

			checkNodeLabels(ctx, cl, "nfs-node", map[string]string{nfsNodeSelectorKey: "", v3Label: ""})
			checkNodeLabels(ctx, cl, "other-node", map[string]string{"project": "other"})
			checkNodeLabels(ctx, cl, "former-nfs-node", map[string]string{"project": "other"})
		})

		It("does not label nodes while NFSv3 support is disabled", func() {
			prepareNode(ctx, cl, "nfs-node", map[string]string{nfsNodeSelectorKey: ""})

			Expect(controller.ReconcileNFSv3Labels(ctx, cl, clusterWideCl, log, false)).To(Succeed())

			checkNodeLabels(ctx, cl, "nfs-node", map[string]string{nfsNodeSelectorKey: ""})
		})

		It("after NFSv3 support is disabled keeps the label only on nodes with pods that use NFS volumes", func() {
			prepareNode(ctx, cl, "idle-node", map[string]string{nfsNodeSelectorKey: "", v3Label: ""})
			prepareNode(ctx, cl, "busy-node", map[string]string{nfsNodeSelectorKey: "", v3Label: ""})
			preparePodWithPVC(ctx, cl, testNamespace, "user-pod", "busy-node", "pvc-v3", provisionerNFS)

			Expect(controller.ReconcileNFSv3Labels(ctx, cl, clusterWideCl, log, false)).To(Succeed())

			checkNodeLabels(ctx, cl, "idle-node", map[string]string{nfsNodeSelectorKey: ""})
			checkNodeLabels(ctx, cl, "busy-node", map[string]string{nfsNodeSelectorKey: "", v3Label: ""})
		})
	})
})

//-------------------------------------------------------------------------------
// Helper functions
//-------------------------------------------------------------------------------

func generateNode(name string, labels map[string]string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: labels,
		},
	}
}

func prepareNode(ctx context.Context, cl client.Client, name string, labels map[string]string) {
	node := generateNode(name, labels)
	Expect(cl.Create(ctx, node)).To(Succeed())

	recheckNode := &corev1.Node{}
	Expect(cl.Get(ctx, client.ObjectKey{Name: name}, recheckNode)).To(Succeed())
	if labels != nil {
		Expect(recheckNode.Labels).To(Equal(labels))
	} else {
		Expect(recheckNode.Labels).To(BeEmpty())
	}
}

func checkNodeLabels(ctx context.Context, cl client.Client, name string, labels map[string]string) {
	node := &corev1.Node{}
	Expect(cl.Get(ctx, client.ObjectKey{Name: name}, node)).To(Succeed())
	Expect(node.Labels).To(Equal(labels))
}

func generateModulePod(name, namespace, nodeName string, lbls map[string]string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels:    lbls,
		},
		Spec: corev1.PodSpec{
			NodeName: nodeName,
		},
	}
}

func prepareModulePod(ctx context.Context, cl client.Client, name, namespace, nodeName string, lbls map[string]string) {
	pod := generateModulePod(name, namespace, nodeName, lbls)
	Expect(cl.Create(ctx, pod)).To(Succeed())

	recheckPod := &corev1.Pod{}
	Expect(cl.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, recheckPod)).To(Succeed())
	Expect(recheckPod.Labels).To(Equal(lbls))
}

func generatePodWithPVC(name, namespace, nodeName, pvcName, _ string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: corev1.PodSpec{
			NodeName: nodeName,
			Volumes: []corev1.Volume{
				{
					Name: "test-vol",
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
							ClaimName: pvcName,
						},
					},
				},
			},
		},
	}
}

func generatePVC(namespace, name, provisioner string, phase corev1.PersistentVolumeClaimPhase) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Annotations: map[string]string{
				"volume.kubernetes.io/storage-provisioner": provisioner,
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{},
		Status: corev1.PersistentVolumeClaimStatus{
			Phase: phase,
		},
	}
}

func makeNodeAsController(ctx context.Context, cl client.Client, nodeName, controllerNamespace string) {
	lease := &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: "external-snapshotter-leader-nfs-csi-k8s-io", Namespace: controllerNamespace},
		Spec: coordinationv1.LeaseSpec{
			HolderIdentity: ptr.To(nodeName),
		},
	}
	Expect(cl.Create(ctx, lease)).To(Succeed())
}

func prepareVolumeSnapshot(
	ctx context.Context,
	cl client.Client,
	namespace, name, nfsProvisioner string, readyToUse *bool,
) {
	preparePVC(ctx, cl, namespace, "some-pvc", nfsProvisioner, corev1.ClaimBound)

	vs := &snapshotv1.VolumeSnapshot{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: snapshotv1.VolumeSnapshotSpec{
			Source: snapshotv1.VolumeSnapshotSource{
				PersistentVolumeClaimName: ptr.To("some-pvc"),
			},
		},
		Status: &snapshotv1.VolumeSnapshotStatus{
			ReadyToUse: readyToUse,
		},
	}
	Expect(cl.Create(ctx, vs)).To(Succeed())

	vs = &snapshotv1.VolumeSnapshot{}
	Expect(cl.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, vs)).To(Succeed())
	Expect(vs.Spec.Source.PersistentVolumeClaimName).To(Equal(ptr.To("some-pvc")))
	Expect(*vs.Status.ReadyToUse).To(Equal(*readyToUse))
}

func preparePVC(
	ctx context.Context,
	cl client.Client,
	namespace, name, nfsProvisioner string, phase corev1.PersistentVolumeClaimPhase,
) {
	pvc := generatePVC(namespace, name, nfsProvisioner, phase)
	Expect(cl.Create(ctx, pvc)).To(Succeed())

	pvc = &corev1.PersistentVolumeClaim{}
	Expect(cl.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, pvc)).To(Succeed())
	Expect(pvc.Annotations).To(HaveKey("volume.kubernetes.io/storage-provisioner"))
	Expect(pvc.Annotations["volume.kubernetes.io/storage-provisioner"]).To(Equal(nfsProvisioner))
	Expect(pvc.Status.Phase).To(Equal(phase))
}

func preparePodWithPVC(
	ctx context.Context,
	cl client.Client,
	namespace, name, nodeName, pvcName, provisioner string,
) {
	preparePVC(ctx, cl, namespace, pvcName, provisioner, corev1.ClaimBound)

	pod := generatePodWithPVC(name, namespace, nodeName, pvcName, provisioner)
	Expect(cl.Create(ctx, pod)).To(Succeed())

	recheckPod := &corev1.Pod{}
	Expect(cl.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, recheckPod)).To(Succeed())
	Expect(recheckPod.Spec.NodeName).To(Equal(nodeName))
	Expect(recheckPod.Spec.Volumes).To(HaveLen(1))
	Expect(recheckPod.Spec.Volumes[0].VolumeSource.PersistentVolumeClaim.ClaimName).To(Equal(pvcName))
}

func checkRemainingPod(ctx context.Context, cl client.Client, namespace, name, nodeName string, labels map[string]string) {
	pod := &corev1.Pod{}
	Expect(cl.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, pod)).To(Succeed())
	Expect(pod.Name).To(Equal(name))
	Expect(pod.Namespace).To(Equal(namespace))
	Expect(pod.Spec.NodeName).To(Equal(nodeName))
	Expect(pod.Labels).To(Equal(labels))
}

func checkRemovedPod(ctx context.Context, cl client.Client, namespace, name string) {
	pod := &corev1.Pod{}
	err := cl.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, pod)
	Expect(err).To(HaveOccurred())
	Expect(k8serrors.IsNotFound(err)).To(BeTrue())
}
