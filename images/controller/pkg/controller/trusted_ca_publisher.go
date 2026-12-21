/*
Copyright 2026 Flant JSC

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
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"reflect"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/deckhouse/csi-nfs/api/v1alpha1"
	"github.com/deckhouse/csi-nfs/lib/go/common/pkg/pembundle"
	d8commonapi "github.com/deckhouse/sds-common-lib/api/v1alpha1"
	"github.com/deckhouse/sds-common-lib/logger"
)

const (
	TrustedCAPublisherName     = "trusted-ca-publisher"
	trustedCAPublisherInterval = 10 * time.Second

	tlsHandoverConfigMapName = "tlshd-handover"
	tlsHandoverProtocolKey   = "protocolVersion"
	tlsHandoverProtocolV1    = "1"

	trustedCAModuleName = "csi-nfs-module"
	trustedCANSCName    = "csi-nfs-nsc-"
	moduleName          = "csi-nfs"

	managedByLabel        = "storage.deckhouse.io/managed-by"
	managedByCSINFS       = "csi-nfs"
	sourceKindAnnotation  = "storage.deckhouse.io/source-kind"
	sourceNameAnnotation  = "storage.deckhouse.io/source-name"
	sourceUIDAnnotation   = "storage.deckhouse.io/source-uid"
	sourceGenAnnotation   = "storage.deckhouse.io/source-generation"
	handoverUIDAnnotation = "storage.deckhouse.io/handover-uid"
)

var trustedCAGVR = schema.GroupVersionResource{
	Group: "storage-foundation.deckhouse.io", Version: "v1alpha1", Resource: "kerneltrustedcas",
}

// TrustedCAPublisher publishes csi-nfs trust sources for storage-foundation.
type TrustedCAPublisher struct {
	reader    client.Reader
	resources dynamic.ResourceInterface
	namespace string
	moduleV2  bool
	interval  time.Duration
	log       logger.Logger
}

type trustedCASource struct {
	name       string
	ca         string
	kind       string
	apiVersion string
	sourceName string
	uid        types.UID
	generation int64
}

func RunTrustedCAPublisher(
	reader client.Reader,
	dynamicClient dynamic.Interface,
	namespace string,
	moduleV2 bool,
	log logger.Logger,
) *TrustedCAPublisher {
	return &TrustedCAPublisher{
		reader: reader, resources: dynamicClient.Resource(trustedCAGVR), namespace: namespace, moduleV2: moduleV2,
		interval: trustedCAPublisherInterval, log: log.Named(TrustedCAPublisherName),
	}
}

func (p *TrustedCAPublisher) NeedLeaderElection() bool { return true }

func (p *TrustedCAPublisher) Start(ctx context.Context) error {
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()

	for {
		if err := p.reconcile(ctx); err != nil {
			p.log.Error("unable to publish trusted certificate authorities", logger.Err(err))
		}

		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (p *TrustedCAPublisher) reconcile(ctx context.Context) error {
	current, err := p.resources.List(ctx, metav1.ListOptions{LabelSelector: managedByLabel + "=" + managedByCSINFS})
	if apierrors.IsNotFound(err) {
		// F0 has no storage-foundation CRD. The bridge keeps its own tlshd and
		// retries discovery, so installing F1 later needs no csi-nfs restart.
		return nil
	}
	if err != nil {
		return fmt.Errorf("listing KernelTrustedCA: %w", err)
	}

	sources, handoverUID, err := p.sources(ctx)
	if err != nil {
		return err
	}

	desired := make(map[string]struct{}, len(sources))
	for _, source := range sources {
		desired[source.name] = struct{}{}
		if err := p.apply(ctx, source, handoverUID); err != nil {
			return err
		}
	}

	for i := range current.Items {
		item := &current.Items[i]
		if _, ok := desired[item.GetName()]; ok {
			continue
		}
		if err := p.resources.Delete(ctx, item.GetName(), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting stale KernelTrustedCA %s: %w", item.GetName(), err)
		}
	}

	return nil
}

func (p *TrustedCAPublisher) sources(ctx context.Context) ([]trustedCASource, types.UID, error) {
	handover := &corev1.ConfigMap{}
	if err := p.reader.Get(ctx, client.ObjectKey{Namespace: p.namespace, Name: tlsHandoverConfigMapName}, handover); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, "", nil
		}
		return nil, "", fmt.Errorf("getting handover ConfigMap: %w", err)
	}
	if handover.Data[tlsHandoverProtocolKey] != tlsHandoverProtocolV1 {
		return nil, handover.UID, nil
	}

	var sources []trustedCASource
	if !p.moduleV2 {
		moduleConfig := &d8commonapi.ModuleConfig{}
		if err := p.reader.Get(ctx, client.ObjectKey{Name: moduleName}, moduleConfig); err != nil && !apierrors.IsNotFound(err) {
			return nil, "", fmt.Errorf("getting ModuleConfig/%s: %w", moduleName, err)
		}
		if moduleConfig.Name != "" {
			if encoded := moduleCA(moduleConfig); encoded != "" {
				sources = append(sources, trustedCASource{
					name: trustedCAModuleName, ca: decodeCA(encoded), kind: "ModuleConfig",
					apiVersion: d8commonapi.SchemeGroupVersion.String(), sourceName: moduleConfig.Name,
					uid: moduleConfig.UID, generation: moduleConfig.Generation,
				})
			}
		}
	} else {
		module := &unstructured.Unstructured{}
		module.SetGroupVersionKind(schema.GroupVersionKind{Group: "deckhouse.io", Version: "v1beta1", Kind: "Module"})
		if err := p.reader.Get(ctx, client.ObjectKey{Name: moduleName}, module); err != nil {
			return nil, "", fmt.Errorf("getting Module/%s: %w", moduleName, err)
		}
		if encoded, found, err := unstructured.NestedString(module.Object, "spec", "settings", "tlsParameters", "ca"); err != nil {
			return nil, "", fmt.Errorf("getting Module/%s settings: %w", moduleName, err)
		} else if found && encoded != "" {
			sources = append(sources, trustedCASource{
				name: trustedCAModuleName, ca: decodeCA(encoded), kind: "Module",
				apiVersion: "deckhouse.io/v1beta1", sourceName: module.GetName(),
				uid: module.GetUID(), generation: module.GetGeneration(),
			})
		}
	}

	classes := &v1alpha1.NFSStorageClassList{}
	if err := p.reader.List(ctx, classes); err != nil {
		return nil, "", fmt.Errorf("listing NFSStorageClass: %w", err)
	}
	for i := range classes.Items {
		class := &classes.Items[i]
		if class.Spec.TLSParameters == nil || class.Spec.TLSParameters.CA == "" {
			continue
		}
		sources = append(sources, trustedCASource{
			name: nscTrustedCAName(class.Name), ca: decodeCA(class.Spec.TLSParameters.CA),
			kind: "NFSStorageClass", apiVersion: v1alpha1.SchemeGroupVersion.String(), sourceName: class.Name,
			uid: class.UID, generation: class.Generation,
		})
	}

	return sources, handover.UID, nil
}

func (p *TrustedCAPublisher) apply(ctx context.Context, source trustedCASource, handoverUID types.UID) error {
	desired := trustedCAObject(source, handoverUID)
	current, err := p.resources.Get(ctx, source.name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = p.resources.Create(ctx, desired, metav1.CreateOptions{})
		if err != nil {
			return fmt.Errorf("creating KernelTrustedCA %s: %w", source.name, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("getting KernelTrustedCA %s: %w", source.name, err)
	}

	annotations := current.GetAnnotations()
	oldKind := annotations[sourceKindAnnotation]
	ownershipTransition := source.name == trustedCAModuleName && source.sourceName == moduleName &&
		((oldKind == "ModuleConfig" && source.kind == "Module") ||
			(oldKind == "Module" && source.kind == "ModuleConfig"))
	if current.GetLabels()[managedByLabel] != managedByCSINFS ||
		annotations[sourceNameAnnotation] != source.sourceName ||
		(oldKind != source.kind && !ownershipTransition) {
		return fmt.Errorf("KernelTrustedCA %s exists and is not owned by source %s/%s", source.name, source.kind, source.sourceName)
	}
	if annotations[sourceUIDAnnotation] != string(source.uid) && !ownershipTransition {
		if err := p.resources.Delete(ctx, source.name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting KernelTrustedCA %s of the previous source UID: %w", source.name, err)
		}
		return nil
	}
	if reflect.DeepEqual(current.Object["spec"], desired.Object["spec"]) &&
		reflect.DeepEqual(current.GetLabels(), desired.GetLabels()) &&
		reflect.DeepEqual(current.GetAnnotations(), desired.GetAnnotations()) &&
		reflect.DeepEqual(current.GetOwnerReferences(), desired.GetOwnerReferences()) {
		return nil
	}

	desired.SetResourceVersion(current.GetResourceVersion())
	desired.SetUID(current.GetUID())
	_, err = p.resources.Update(ctx, desired, metav1.UpdateOptions{})
	if err != nil {
		return fmt.Errorf("updating KernelTrustedCA %s: %w", source.name, err)
	}
	return nil
}

func trustedCAObject(source trustedCASource, handoverUID types.UID) *unstructured.Unstructured {
	// Deckhouse owns Module and ModuleConfig finalizers. A CA still follows
	// its module owner through garbage collection without delaying its deletion.
	blockOwnerDeletion := source.kind == "NFSStorageClass"
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": trustedCAGVR.Group + "/" + trustedCAGVR.Version,
		"kind":       "KernelTrustedCA",
		"metadata": map[string]interface{}{
			"name":   source.name,
			"labels": map[string]interface{}{managedByLabel: managedByCSINFS},
			"annotations": map[string]interface{}{
				sourceKindAnnotation: source.kind, sourceNameAnnotation: source.sourceName,
				sourceUIDAnnotation: string(source.uid), sourceGenAnnotation: fmt.Sprint(source.generation),
				handoverUIDAnnotation: string(handoverUID),
			},
			"ownerReferences": []interface{}{map[string]interface{}{
				"apiVersion": source.apiVersion, "kind": source.kind, "name": source.sourceName,
				"uid": string(source.uid), "controller": true, "blockOwnerDeletion": blockOwnerDeletion,
			}},
		},
		"spec": map[string]interface{}{"ca": source.ca},
	}}
}

func moduleCA(moduleConfig *d8commonapi.ModuleConfig) string {
	tlsParameters, ok := moduleConfig.Spec.Settings["tlsParameters"].(map[string]interface{})
	if !ok {
		return ""
	}
	ca, _ := tlsParameters["ca"].(string)
	return ca
}

func decodeCA(encoded string) string {
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return pembundle.InvalidDataPlaceholder + "\n"
	}
	normalized, _ := pembundle.NormalizeCertificates(decoded)
	return string(normalized)
}

func nscTrustedCAName(name string) string {
	sum := sha256.Sum256([]byte(name))
	return trustedCANSCName + hex.EncodeToString(sum[:8])
}
