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

package schedulerextenderenabler

import (
	"testing"

	"github.com/deckhouse/module-sdk/testing/framework"
)

const (
	plainClass = `
---
apiVersion: storage.deckhouse.io/v1alpha1
kind: NFSStorageClass
metadata:
  name: plain
spec:
  connection: {host: server, share: /, nfsVersion: "4.1"}
`
	tlsClass = `
---
apiVersion: storage.deckhouse.io/v1alpha1
kind: NFSStorageClass
metadata:
  name: tls
spec:
  connection: {host: server, share: /, nfsVersion: "4.2", tls: true}
`
	selectedClass = `
---
apiVersion: storage.deckhouse.io/v1alpha1
kind: NFSStorageClass
metadata:
  name: selected
spec:
  connection: {host: server, share: /, nfsVersion: "4.1"}
  workloadNodes: {nodeSelector: {matchExpressions: [{key: nfs, operator: Exists}]}}
`
	node = `
---
apiVersion: v1
kind: Node
metadata:
  name: node
`
	noTLSNode = `
---
apiVersion: v1
kind: Node
metadata:
  name: no-tls-node
  labels: {storage.deckhouse.io/tls-handshake: unsupported}
`
)

func TestSchedulerExtenderEnabled(t *testing.T) {
	for name, tt := range map[string]struct {
		state string
		want  bool
	}{
		"no classes":          {node + noTLSNode, false},
		"a class without TLS": {plainClass + node + noTLSNode, false},
		"a class with TLS":    {tlsClass + node, false},
		"a class with TLS and an unsupported node": {plainClass + tlsClass + node + noTLSNode, true},
		"a class with a node selector":             {plainClass + selectedClass + node, true},
	} {
		t.Run(name, func(t *testing.T) {
			hec := framework.NewHookExecutionConfig(t, hookConfig, mainHook,
				framework.WithInitialValues(`{"csiNfs":{"internal":{}}}`),
				framework.WithCRD("storage.deckhouse.io", "v1alpha1", "NFSStorageClass", false))
			hec.KubeStateSet(tt.state)
			hec.RunHook()
			if err := hec.HookError(); err != nil {
				t.Fatal(err)
			}
			got := hec.ValuesGet("csiNfs.internal.shedulerExtenderEnabled")
			if !got.Exists() || got.Bool() != tt.want {
				t.Fatalf("want %v, got %s", tt.want, got.Raw)
			}
		})
	}
}
