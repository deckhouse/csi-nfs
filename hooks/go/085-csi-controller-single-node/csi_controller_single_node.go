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

package csicontrollersinglenode

import (
	"context"
	"fmt"
	"time"

	"github.com/deckhouse/module-sdk/pkg"
	"github.com/deckhouse/module-sdk/pkg/registry"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/deckhouse/csi-nfs/hooks/go/consts"
)

const (
	nodeSnapshotName = "csi-controller-nodes"
	// The module controller sets the label, see ReconcileControllerNodes.
	controllerNodeLabelKey = "storage.deckhouse.io/csi-nfs-controller-node"
)

var hookConfig = &pkg.HookConfig{
	Kubernetes: []pkg.KubernetesConfig{
		{
			Name:                         nodeSnapshotName,
			APIVersion:                   "v1",
			Kind:                         "Node",
			LabelSelector:                &metav1.LabelSelector{MatchLabels: map[string]string{controllerNodeLabelKey: ""}},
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

// Two replicas of csi-controller cannot share a node. If only one node may run it, the second replica stays Pending,
// and a rolling update never finishes: it may not stop the only running replica, which occupies the node.
func mainHook(_ context.Context, input *pkg.HookInput) error {
	input.Values.Set(consts.ModuleName+".internal.csiControllerSingleNode", len(input.Snapshots.Get(nodeSnapshotName)) == 1)
	return nil
}

func ptr[T any](a T) *T {
	return &a
}
