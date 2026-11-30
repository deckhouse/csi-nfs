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

package cachescope_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/deckhouse/csi-nfs/api/v1alpha1"
	"github.com/deckhouse/csi-nfs/images/csi-nfs-scheduler-extender/pkg/cachescope"
	"github.com/deckhouse/csi-nfs/images/csi-nfs-scheduler-extender/pkg/consts"
	"github.com/deckhouse/csi-nfs/images/csi-nfs-scheduler-extender/pkg/scheduler"
	"github.com/deckhouse/sds-common-lib/logger"
)

const namespace = "app"

func ptr[T any](v T) *T { return &v }

func fullPVC(name, storageClass, volume string, annotations map[string]string) *corev1.PersistentVolumeClaim {
	all := map[string]string{
		"pv.kubernetes.io/bind-completed":      "yes",
		"volume.kubernetes.io/selected-node":   "node-a",
		corev1.LastAppliedConfigAnnotation:     `{"kind":"PersistentVolumeClaim"}`,
		"pv.kubernetes.io/bound-by-controller": "yes",
		"example.com/unrelated":                "value",
	}
	for k, v := range annotations {
		all[k] = v
	}
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			Namespace:       namespace,
			UID:             "uid-" + "pvc-" + "1",
			ResourceVersion: "42",
			Labels:          map[string]string{"app": "db"},
			Annotations:     all,
			Finalizers:      []string{"kubernetes.io/pvc-protection"},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
			Resources:        corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}},
			StorageClassName: ptr(storageClass),
			VolumeMode:       ptr(corev1.PersistentVolumeFilesystem),
			VolumeName:       volume,
		},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
	}
}

func TestTrimPersistentVolumeClaimKeepsWhatTheFilterReads(t *testing.T) {
	in := fullPVC("data", "nfs", "pv-data", map[string]string{
		"volume.kubernetes.io/storage-provisioner":      consts.CSINFSProvisioner,
		"volume.beta.kubernetes.io/storage-provisioner": consts.CSINFSProvisioner,
	})
	got, err := cachescope.TrimPersistentVolumeClaim(in.DeepCopy())
	if err != nil {
		t.Fatal(err)
	}
	want := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "data",
			Namespace:       namespace,
			UID:             in.UID,
			ResourceVersion: "42",
			Annotations: map[string]string{
				"volume.kubernetes.io/storage-provisioner":      consts.CSINFSProvisioner,
				"volume.beta.kubernetes.io/storage-provisioner": consts.CSINFSProvisioner,
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{StorageClassName: ptr("nfs"), VolumeName: "pv-data"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("trimmed PVC\n got %+v\nwant %+v", got, want)
	}
}

func TestTrimPersistentVolumeClaimWithoutProvisionerAnnotations(t *testing.T) {
	got, err := cachescope.TrimPersistentVolumeClaim(fullPVC("data", "nfs", "", nil))
	if err != nil {
		t.Fatal(err)
	}
	if a := got.(*corev1.PersistentVolumeClaim).Annotations; a != nil {
		t.Fatalf("annotations = %v, want none", a)
	}
}

func TestTrimStorageClassKeepsTheProvisioner(t *testing.T) {
	in := &storagev1.StorageClass{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "nfs",
			ResourceVersion: "7",
			Annotations:     map[string]string{"storageclass.kubernetes.io/is-default-class": "true"},
			Labels:          map[string]string{"heritage": "deckhouse"},
		},
		Provisioner:  consts.CSINFSProvisioner,
		Parameters:   map[string]string{"server": "10.0.0.1", "share": "/export"},
		MountOptions: []string{"nfsvers=4.1"},
	}
	got, err := cachescope.TrimStorageClass(in)
	if err != nil {
		t.Fatal(err)
	}
	want := &storagev1.StorageClass{
		ObjectMeta:  metav1.ObjectMeta{Name: "nfs", ResourceVersion: "7"},
		Provisioner: consts.CSINFSProvisioner,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("trimmed StorageClass\n got %+v\nwant %+v", got, want)
	}
}

func TestTrimNodeMetadataKeepsLabels(t *testing.T) {
	in := &metav1.PartialObjectMetadata{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Node"},
		ObjectMeta: metav1.ObjectMeta{
			Name:          "node-a",
			Labels:        map[string]string{"kubernetes.io/os": "linux"},
			Annotations:   map[string]string{"csi.volume.kubernetes.io/nodeid": `{"nfs.csi.k8s.io":"node-a"}`},
			ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "kubelet", Operation: metav1.ManagedFieldsOperationUpdate}},
		},
	}
	got, err := cachescope.TrimNodeMetadata(in)
	if err != nil {
		t.Fatal(err)
	}
	node := got.(*metav1.PartialObjectMetadata)
	if node.Annotations != nil || node.ManagedFields != nil {
		t.Fatalf("annotations %v and managedFields %v must be dropped", node.Annotations, node.ManagedFields)
	}
	if !reflect.DeepEqual(node.Labels, map[string]string{"kubernetes.io/os": "linux"}) || node.Name != "node-a" {
		t.Fatalf("name and labels must stay: %+v", node.ObjectMeta)
	}
}

func TestTransformsPassOtherObjectsThrough(t *testing.T) {
	for name, transform := range map[string]func(any) (any, error){
		"pvc":  cachescope.TrimPersistentVolumeClaim,
		"sc":   cachescope.TrimStorageClass,
		"node": cachescope.TrimNodeMetadata,
	} {
		in := "not an object"
		got, err := transform(in)
		if err != nil || got != in {
			t.Errorf("%s: got %v, %v; want the input back", name, got, err)
		}
	}
}

func TestByObjectCoversTheHotPathKinds(t *testing.T) {
	byObject := cachescope.ByObject()
	if len(byObject) != 3 {
		t.Fatalf("ByObject has %d kinds, want 3", len(byObject))
	}
	for obj, cfg := range byObject {
		if cfg.Transform == nil {
			t.Errorf("%T has no transform", obj)
		}
		if cfg.Label != nil || cfg.Field != nil || cfg.Namespaces != nil {
			t.Errorf("%T: the cache scope must not change which objects are cached", obj)
		}
	}
}

func scheme(t *testing.T) *runtime.Scheme {
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, v1alpha1.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func trimmed(t *testing.T, obj client.Object) client.Object {
	var transform func(any) (any, error)
	switch obj.(type) {
	case *corev1.PersistentVolumeClaim:
		transform = cachescope.TrimPersistentVolumeClaim
	case *storagev1.StorageClass:
		transform = cachescope.TrimStorageClass
	case *corev1.Node:
		transform = cachescope.TrimNodeMetadata
	default:
		return obj
	}
	out, err := transform(obj.DeepCopyObject())
	if err != nil {
		t.Fatal(err)
	}
	o := out.(client.Object)
	o.SetResourceVersion("")
	return o
}

func filter(t *testing.T, objects []client.Object, pod *corev1.Pod, nodes []string) (int, scheduler.ExtenderFilterResult) {
	t.Helper()
	cl := fake.NewClientBuilder().WithScheme(scheme(t)).WithObjects(objects...).Build()
	handler, err := scheduler.NewHandler(context.Background(), cl, logger.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(scheduler.ExtenderArgs{Pod: pod, NodeNames: &nodes})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/scheduler/filter", bytes.NewReader(body)))
	var result scheduler.ExtenderFilterResult
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, result
}

func TestFilterDecidesTheSameOnTrimmedObjects(t *testing.T) {
	node := func(name string, labels map[string]string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Labels:      labels,
			Annotations: map[string]string{"node.alpha.kubernetes.io/ttl": "0"},
		}}
	}
	objects := []client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}},
		node("node-a", map[string]string{"kubernetes.io/os": "linux", "project": "a"}),
		node("node-b", map[string]string{"kubernetes.io/os": "linux", "project": "b"}),
		node("node-c", map[string]string{"kubernetes.io/os": "windows"}),
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "nfs-a"}, Provisioner: consts.CSINFSProvisioner},
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "nfs-default"}, Provisioner: consts.CSINFSProvisioner},
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "other"}, Provisioner: "other.csi.example.com"},
		&v1alpha1.NFSStorageClass{
			ObjectMeta: metav1.ObjectMeta{Name: "nfs-a"},
			Spec: v1alpha1.NFSStorageClassSpec{WorkloadNodes: &v1alpha1.NFSStorageClassWorkloadNodes{
				NodeSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"project": "a"}},
			}},
		},
		&v1alpha1.NFSStorageClass{ObjectMeta: metav1.ObjectMeta{Name: "nfs-default"}},
		&corev1.PersistentVolume{
			ObjectMeta: metav1.ObjectMeta{Name: "pv-static"},
			Spec: corev1.PersistentVolumeSpec{PersistentVolumeSource: corev1.PersistentVolumeSource{
				CSI: &corev1.CSIPersistentVolumeSource{Driver: consts.CSINFSProvisioner, VolumeHandle: "h"},
			}},
		},
		fullPVC("by-annotation", "nfs-a", "", map[string]string{"volume.kubernetes.io/storage-provisioner": consts.CSINFSProvisioner}),
		fullPVC("by-beta-annotation", "nfs-a", "", map[string]string{"volume.beta.kubernetes.io/storage-provisioner": consts.CSINFSProvisioner}),
		fullPVC("by-storage-class", "nfs-default", "", nil),
		&v1alpha1.NFSStorageClass{ObjectMeta: metav1.ObjectMeta{Name: "nfs-static"}},
		fullPVC("by-volume", "nfs-static", "pv-static", nil),
		fullPVC("unknown-class", "missing", "", nil),
		fullPVC("other", "other", "", map[string]string{"volume.kubernetes.io/storage-provisioner": "other.csi.example.com"}),
	}
	trimmedObjects := make([]client.Object, 0, len(objects))
	for _, obj := range objects {
		trimmedObjects = append(trimmedObjects, trimmed(t, obj))
	}

	nodes := []string{"node-a", "node-b", "node-c"}
	for _, claims := range [][]string{
		{"by-annotation"},
		{"by-beta-annotation"},
		{"by-storage-class"},
		{"by-volume"},
		{"by-annotation", "by-storage-class"},
		{"unknown-class"},
		{"missing-claim"},
		{"other"},
		{"other", "by-storage-class"},
		{},
	} {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pod", Namespace: namespace}}
		for _, claim := range claims {
			pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{
				Name:         claim,
				VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}},
			})
		}
		fullCode, full := filter(t, objects, pod, nodes)
		trimCode, trim := filter(t, trimmedObjects, pod, nodes)
		if fullCode != trimCode || !reflect.DeepEqual(full, trim) {
			t.Errorf("claims %v: full objects give %d %+v, trimmed give %d %+v", claims, fullCode, full, trimCode, trim)
		}
		t.Logf("claims %v: %d %v", claims, fullCode, full.NodeNames)
	}
}
