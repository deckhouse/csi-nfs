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
	"strings"
	"testing"
)

// external-snapshotter names its leader-election Lease
// "external-snapshotter-leader-" followed by the driver name with only "/"
// replaced by "-"; every other character, including the dots in
// "nfs.csi.k8s.io", is kept. csiNFSExternalSnapshotterLeaseName must follow
// the same rule, or GetCCSIControllerNodeName never finds the real lease and
// ReconcileNodeSelector errors out before it removes a label from any node.
func TestExternalSnapshotterLeaseNameMatchesTheSidecarConvention(t *testing.T) {
	want := "external-snapshotter-leader-" + strings.ReplaceAll(NFSStorageClassProvisioner, "/", "-")
	if csiNFSExternalSnapshotterLeaseName != want {
		t.Fatalf("csiNFSExternalSnapshotterLeaseName = %q, want %q", csiNFSExternalSnapshotterLeaseName, want)
	}
}
