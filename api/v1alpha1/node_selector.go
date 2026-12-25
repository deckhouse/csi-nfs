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

package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

const (
	// TLSHandshakeNodeLabelKey is the label the storage-foundation module sets, with the value
	// TLSHandshakeUnsupported, on a node whose kernel cannot serve RPC-with-TLS.
	TLSHandshakeNodeLabelKey = "storage.deckhouse.io/tls-handshake"
	TLSHandshakeUnsupported  = "unsupported"
)

// UsesTLS reports whether the volumes of the class are mounted with RPC-with-TLS.
func (c *NFSStorageClass) UsesTLS() bool {
	return c.Spec.Connection != nil && (c.Spec.Connection.Tls || c.Spec.Connection.Mtls)
}

// EffectiveNodeSelector returns the selector of the nodes that can mount the volumes of the class: its own one, or
// defaultSelector if the class has none, without the nodes that cannot serve RPC-with-TLS if the class needs it.
func (c *NFSStorageClass) EffectiveNodeSelector(defaultSelector *metav1.LabelSelector) *metav1.LabelSelector {
	selector := defaultSelector
	if c.Spec.WorkloadNodes != nil && c.Spec.WorkloadNodes.NodeSelector != nil {
		selector = c.Spec.WorkloadNodes.NodeSelector
	}
	if !c.UsesTLS() {
		return selector
	}
	selector = selector.DeepCopy()
	selector.MatchExpressions = append(selector.MatchExpressions, metav1.LabelSelectorRequirement{
		Key:      TLSHandshakeNodeLabelKey,
		Operator: metav1.LabelSelectorOpNotIn,
		Values:   []string{TLSHandshakeUnsupported},
	})
	return selector
}
