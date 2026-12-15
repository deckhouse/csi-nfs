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

import "testing"

// external-snapshotter passes "external-snapshotter-leader-" + driver name to
// csi-lib-utils leaderelection, which sanitizes it before creating the Lease.
// The real Lease for nfs.csi.k8s.io is therefore named with dashes only.
func TestExternalSnapshotterLeaseNameMatchesTheRealLease(t *testing.T) {
	const want = "external-snapshotter-leader-nfs-csi-k8s-io"
	if csiNFSExternalSnapshotterLeaseName != want {
		t.Fatalf("csiNFSExternalSnapshotterLeaseName = %q, want %q", csiNFSExternalSnapshotterLeaseName, want)
	}
}

func TestSanitizeLeaseName(t *testing.T) {
	for in, want := range map[string]string{
		"a-b":            "a-b",
		"nfs.csi.k8s.io": "nfs-csi-k8s-io",
		"x/y":            "x-y",
		"name.":          "name-X",
		"name-":          "name-X",
		"A_b c0":         "A-b-c0",
	} {
		if got := sanitizeLeaseName(in); got != want {
			t.Errorf("sanitizeLeaseName(%q) = %q, want %q", in, got, want)
		}
	}
}
