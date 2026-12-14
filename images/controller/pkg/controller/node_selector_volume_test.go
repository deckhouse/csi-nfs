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
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/deckhouse/sds-common-lib/logger"
)

// The NFS driver does not require attachment, so the pods on a node are the
// only evidence that it still mounts an NFS volume. A statically provisioned
// volume carries no provisioner annotation on its claim, so the bound
// PersistentVolume has to be consulted, an inline CSI volume has no claim
// at all, and a generic ephemeral volume has a claim named after the pod.
func TestPodsMapWithNFSVolumeSeesEveryNFSVolume(t *testing.T) {
	const ns = "workload"
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	claim := func(name, volumeName string, annotations map[string]string) *corev1.PersistentVolumeClaim {
		return &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Annotations: annotations},
			Spec:       corev1.PersistentVolumeClaimSpec{VolumeName: volumeName},
		}
	}
	volume := func(name, driver string) *corev1.PersistentVolume {
		return &corev1.PersistentVolume{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: corev1.PersistentVolumeSpec{PersistentVolumeSource: corev1.PersistentVolumeSource{
				CSI: &corev1.CSIPersistentVolumeSource{Driver: driver, VolumeHandle: name},
			}},
		}
	}
	podWithClaim := func(name, node, claimName string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: corev1.PodSpec{NodeName: node, Volumes: []corev1.Volume{{
				Name:         "data",
				VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claimName}},
			}}},
		}
	}

	ephemeral := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "ephemeral", Namespace: ns},
		Spec: corev1.PodSpec{NodeName: "node-ephemeral", Volumes: []corev1.Volume{{
			Name:         "scratch",
			VolumeSource: corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{}},
		}}},
	}
	ephemeralNotCreated := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "ephemeral-new", Namespace: ns},
		Spec: corev1.PodSpec{NodeName: "node-ephemeral-new", Volumes: []corev1.Volume{{
			Name:         "scratch",
			VolumeSource: corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{}},
		}}},
	}

	inline := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "inline", Namespace: ns},
		Spec: corev1.PodSpec{NodeName: "node-inline", Volumes: []corev1.Volume{{
			Name:         "data",
			VolumeSource: corev1.VolumeSource{CSI: &corev1.CSIVolumeSource{Driver: NFSStorageClassProvisioner}},
		}}},
	}

	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		claim("dynamic", "pv-dynamic", map[string]string{"volume.kubernetes.io/storage-provisioner": NFSStorageClassProvisioner}),
		volume("pv-dynamic", NFSStorageClassProvisioner),
		claim("static", "pv-static", nil),
		volume("pv-static", NFSStorageClassProvisioner),
		claim("foreign", "pv-foreign", nil),
		volume("pv-foreign", "other.csi.example.com"),
		claim("pending", "", nil),
		podWithClaim("dynamic", "node-dynamic", "dynamic"),
		podWithClaim("static", "node-static", "static"),
		podWithClaim("foreign", "node-foreign", "foreign"),
		podWithClaim("pending", "node-pending", "pending"),
		claim("ephemeral-scratch", "pv-ephemeral", map[string]string{"volume.kubernetes.io/storage-provisioner": NFSStorageClassProvisioner}),
		volume("pv-ephemeral", NFSStorageClassProvisioner),
		ephemeral,
		ephemeralNotCreated,
		inline,
	).Build()

	namespaces := &corev1.NamespaceList{Items: []corev1.Namespace{{ObjectMeta: metav1.ObjectMeta{Name: ns}}}}
	got, err := GetPodsMapWithNFSVolume(context.Background(), client.Reader(cl), logger.NewNop(), namespaces)
	if err != nil {
		t.Fatal(err)
	}

	for _, node := range []string{"node-dynamic", "node-static", "node-inline", "node-ephemeral"} {
		if len(got[node]) != 1 {
			t.Errorf("%s: pods with an NFS volume = %d, want 1", node, len(got[node]))
		}
	}
	for _, node := range []string{"node-foreign", "node-pending", "node-ephemeral-new"} {
		if len(got[node]) != 0 {
			t.Errorf("%s: pods with an NFS volume = %d, want 0", node, len(got[node]))
		}
	}
}
