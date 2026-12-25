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

package schedulerextenderenabler

import (
	"context"
	"fmt"
	"time"

	"github.com/deckhouse/module-sdk/pkg"
	"github.com/deckhouse/module-sdk/pkg/registry"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/deckhouse/csi-nfs/api/v1alpha1"
	"github.com/deckhouse/csi-nfs/hooks/go/consts"
)

const (
	NFSStorageClassSnapshotName    = "nfs-storage-classes"
	tlsUnsupportedNodeSnapshotName = "tls-unsupported-nodes"
)

var hookConfig = &pkg.HookConfig{
	Kubernetes: []pkg.KubernetesConfig{
		{
			Name:                         NFSStorageClassSnapshotName,
			APIVersion:                   "storage.deckhouse.io/v1alpha1",
			Kind:                         "NFSStorageClass",
			ExecuteHookOnEvents:          ptr(true),
			ExecuteHookOnSynchronization: ptr(true),
			JqFilter:                     `{"nodeSelector": .spec.workloadNodes.nodeSelector, "tls": ((.spec.connection.tls // false) or (.spec.connection.mtls // false))}`,
			AllowFailure:                 ptr(true),
		},
		{
			Name:                         tlsUnsupportedNodeSnapshotName,
			APIVersion:                   "v1",
			Kind:                         "Node",
			LabelSelector:                &metav1.LabelSelector{MatchLabels: map[string]string{v1alpha1.TLSHandshakeNodeLabelKey: v1alpha1.TLSHandshakeUnsupported}},
			ExecuteHookOnEvents:          ptr(true),
			ExecuteHookOnSynchronization: ptr(true),
			JqFilter:                     ".metadata.name",
			AllowFailure:                 ptr(true),
		},
	},
	Settings: &pkg.HookConfigSettings{
		ExecutionMinInterval: time.Second * 3,
		ExecutionBurst:       1,
	},
	Queue: fmt.Sprintf("modules/%s", consts.ModuleName),
}

var _ = registry.RegisterFunc(hookConfig, mainHook)

type storageClass struct {
	NodeSelector *metav1.LabelSelector `json:"nodeSelector"`
	TLS          bool                  `json:"tls"`
}

// The extender keeps the pods off the nodes a class does not allow, so it is needed when a class has a node selector,
// or needs RPC-with-TLS while some nodes cannot serve it.
func mainHook(_ context.Context, input *pkg.HookInput) error {
	hasUnsupportedNodes := len(input.Snapshots.Get(tlsUnsupportedNodeSnapshotName)) > 0
	shouldEnable := false
	for _, snapshot := range input.Snapshots.Get(NFSStorageClassSnapshotName) {
		var class storageClass
		if err := snapshot.UnmarshalTo(&class); err != nil {
			return fmt.Errorf("reading the snapshot of an NFSStorageClass: %w", err)
		}
		hasSelector := class.NodeSelector != nil && (class.NodeSelector.MatchLabels != nil || class.NodeSelector.MatchExpressions != nil)
		shouldEnable = shouldEnable || hasSelector || (class.TLS && hasUnsupportedNodes)
	}
	input.Values.Set(fmt.Sprintf("%v.internal.shedulerExtenderEnabled", consts.ModuleName), shouldEnable)
	return nil
}

func ptr[T any](a T) *T {
	return &a
}
