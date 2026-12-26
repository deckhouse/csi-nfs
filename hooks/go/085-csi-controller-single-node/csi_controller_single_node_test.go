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
	const (
		ready    = `{status: {conditions: [{type: Ready, status: "True"}]}}`
		cordoned = `{spec: {unschedulable: true}, status: {conditions: [{type: Ready, status: "True"}]}}`
		notReady = `{status: {conditions: [{type: Ready, status: Unknown}]}}`
	)
	for name, tt := range map[string]struct {
		nodes  []string
		single bool
		lacks  bool
	}{
		"not labelled yet":        {nil, false, false},
		"one":                     {[]string{ready}, true, false},
		"one, and it is cordoned": {[]string{cordoned}, true, false},
		"two":                     {[]string{ready, ready}, false, false},
		"two, one cordoned":       {[]string{ready, cordoned}, false, true},
		"two, one not ready":      {[]string{ready, notReady}, false, true},
		"three, one cordoned":     {[]string{ready, ready, cordoned}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			state := otherNode
			for i, node := range tt.nodes {
				state += fmt.Sprintf("\n---\n{apiVersion: v1, kind: Node, metadata: {name: node-%d, labels: {%s: \"\"}}, %s\n", i, controllerNodeLabelKey, node[1:])
			}
			hec := framework.NewHookExecutionConfig(t, hookConfig, mainHook, framework.WithInitialValues(`{"csiNfs":{"internal":{}}}`))
			hec.KubeStateSet(state)
			hec.RunHook()
			if err := hec.HookError(); err != nil {
				t.Fatal(err)
			}
			for value, want := range map[string]bool{"csiControllerSingleNode": tt.single, "csiControllerLacksNodes": tt.lacks} {
				if got := hec.ValuesGet("csiNfs.internal." + value); !got.Exists() || got.Bool() != want {
					t.Errorf("%s: want %v, got %s", value, want, got.Raw)
				}
			}
		})
	}
}
