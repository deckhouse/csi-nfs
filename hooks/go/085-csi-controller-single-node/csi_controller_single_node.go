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
			JqFilter:                     `((.spec.unschedulable // false) | not) and any(.status.conditions[]?; .type == "Ready" and .status == "True")`,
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

// Two replicas of csi-controller cannot share a node.
//
// If only one node may run it, it has one replica, or the second one would stay Pending.
//
// If two nodes may, but only one can take a pod now, a rolling update never finishes: it may not stop the last running
// replica, which occupies that node. Then the update may stop both. The number of replicas stays: with one replica left,
// it could be the one on the cordoned node, and nothing would move it when that node fails.
func mainHook(_ context.Context, input *pkg.HookInput) error {
	nodes, available := input.Snapshots.Get(nodeSnapshotName), 0
	for _, node := range nodes {
		var ok bool
		if err := node.UnmarshalTo(&ok); err != nil {
			return fmt.Errorf("reading the snapshot of a node: %w", err)
		}
		if ok {
			available++
		}
	}
	input.Values.Set(consts.ModuleName+".internal.csiControllerSingleNode", len(nodes) == 1)
	input.Values.Set(consts.ModuleName+".internal.csiControllerLacksNodes", len(nodes) > 1 && available < 2)
	return nil
}

func ptr[T any](a T) *T {
	return &a
}
