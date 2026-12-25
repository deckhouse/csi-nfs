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
	"fmt"
	"testing"

	"github.com/deckhouse/module-sdk/testing/framework"
)

func TestCSIControllerSingleNode(t *testing.T) {
	const otherNode = `
---
apiVersion: v1
kind: Node
metadata:
  name: other
  labels: {storage.deckhouse.io/csi-nfs-node: ""}
`
	for count, want := range map[int]bool{0: false, 1: true, 2: false} {
		t.Run(fmt.Sprintf("%d nodes", count), func(t *testing.T) {
			state := otherNode
			for i := range count {
				state += fmt.Sprintf(`
---
apiVersion: v1
kind: Node
metadata:
  name: node-%d
  labels: {%s: ""}
`, i, controllerNodeLabelKey)
			}
			hec := framework.NewHookExecutionConfig(t, hookConfig, mainHook, framework.WithInitialValues(`{"csiNfs":{"internal":{}}}`))
			hec.KubeStateSet(state)
			hec.RunHook()
			if err := hec.HookError(); err != nil {
				t.Fatal(err)
			}
			got := hec.ValuesGet("csiNfs.internal.csiControllerSingleNode")
			if !got.Exists() || got.Bool() != want {
				t.Fatalf("want %v, got %s", want, got.Raw)
			}
		})
	}
}
