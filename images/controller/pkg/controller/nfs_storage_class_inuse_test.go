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
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apiruntime "k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/deckhouse/csi-nfs/api/v1alpha1"
	"github.com/deckhouse/sds-common-lib/conditions"
	"github.com/deckhouse/sds-common-lib/inuse"
	"github.com/deckhouse/sds-common-lib/logger"
)

const testInUseControllerNamespace = "d8-csi-nfs"

func boundPVUsingSecretForDeletion(name, secretNamespace, secretName string) *corev1.PersistentVolume {
	return &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Annotations: map[string]string{
				inuse.ProvisionerSecretName:      secretName,
				inuse.ProvisionerSecretNamespace: secretNamespace,
			},
		},
		Spec: corev1.PersistentVolumeSpec{
			PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimDelete,
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				CSI: &corev1.CSIPersistentVolumeSource{Driver: NFSStorageClassProvisioner},
			},
		},
		Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeBound},
	}
}

func newInUseTestClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()

	scheme := apiruntime.NewScheme()
	for _, add := range []func(*apiruntime.Scheme) error{v1alpha1.AddToScheme, corev1.AddToScheme, storagev1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatalf("adding scheme: %v", err)
		}
	}

	return fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&v1alpha1.NFSStorageClass{}).
		WithObjects(objs...).
		Build()
}

func boundPVUsing(name, storageClassName string) *corev1.PersistentVolume {
	return &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: corev1.PersistentVolumeSpec{
			StorageClassName:              storageClassName,
			PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimDelete,
		},
		Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeBound},
	}
}

// deleteStorageClass must not remove a class a PersistentVolume still uses:
// doing so would strand the volume without the class that provisioned it.
func TestDeleteStorageClassBlocksOnPersistentVolumeInUse(t *testing.T) {
	ctx := context.Background()
	sc := &storagev1.StorageClass{
		ObjectMeta:  metav1.ObjectMeta{Name: "nfs-sc", Finalizers: []string{NFSStorageClassControllerFinalizerName}},
		Provisioner: NFSStorageClassProvisioner,
	}
	pv := boundPVUsing("pv-1", sc.Name)
	cl := newInUseTestClient(t, sc, pv)

	err := deleteStorageClass(ctx, cl, cl, sc)
	if err == nil {
		t.Fatal("deleteStorageClass succeeded for a StorageClass still used by a PersistentVolume")
	}
	if !inuse.IsInUse(err) {
		t.Errorf("err = %v, want an *inuse.Error", err)
	}

	got := &storagev1.StorageClass{}
	if err := cl.Get(ctx, client.ObjectKey{Name: sc.Name}, got); err != nil {
		t.Fatalf("getting the StorageClass: %v", err)
	}
	if len(got.Finalizers) != 1 {
		t.Errorf("finalizers = %v, want the StorageClass untouched", got.Finalizers)
	}
}

// deleteStorageClass proceeds once nothing uses the class.
func TestDeleteStorageClassSucceedsWhenUnused(t *testing.T) {
	ctx := context.Background()
	sc := &storagev1.StorageClass{
		ObjectMeta:  metav1.ObjectMeta{Name: "nfs-sc", Finalizers: []string{NFSStorageClassControllerFinalizerName}},
		Provisioner: NFSStorageClassProvisioner,
	}
	cl := newInUseTestClient(t, sc)

	if err := deleteStorageClass(ctx, cl, cl, sc); err != nil {
		t.Fatalf("deleteStorageClass: %v", err)
	}

	got := &storagev1.StorageClass{}
	err := cl.Get(ctx, client.ObjectKey{Name: sc.Name}, got)
	if !apierrors.IsNotFound(err) {
		t.Errorf("the StorageClass should be gone, got err = %v", err)
	}
}

// recreateStorageClass must leave the existing class alone, parameters and
// all, when a PersistentVolume still uses it: deleting and failing to create
// again would otherwise leave provisioned volumes without any class at all.
func TestRecreateStorageClassBlocksOnPersistentVolumeInUse(t *testing.T) {
	ctx := context.Background()
	oldSC := &storagev1.StorageClass{
		ObjectMeta:  metav1.ObjectMeta{Name: "nfs-sc", Finalizers: []string{NFSStorageClassControllerFinalizerName}},
		Provisioner: NFSStorageClassProvisioner,
		Parameters:  map[string]string{"server": "old.example.com"},
	}
	newSC := &storagev1.StorageClass{
		ObjectMeta:  metav1.ObjectMeta{Name: "nfs-sc", Finalizers: []string{NFSStorageClassControllerFinalizerName}},
		Provisioner: NFSStorageClassProvisioner,
		Parameters:  map[string]string{"server": "new.example.com"},
	}
	pv := boundPVUsing("pv-1", oldSC.Name)
	cl := newInUseTestClient(t, oldSC, pv)

	err := recreateStorageClass(ctx, cl, cl, oldSC, newSC)
	if err == nil {
		t.Fatal("recreateStorageClass succeeded for a StorageClass still used by a PersistentVolume")
	}
	if !inuse.IsInUse(err) {
		t.Errorf("err = %v, want an *inuse.Error", err)
	}

	got := &storagev1.StorageClass{}
	if err := cl.Get(ctx, client.ObjectKey{Name: oldSC.Name}, got); err != nil {
		t.Fatalf("getting the StorageClass: %v", err)
	}
	if got.Parameters["server"] != "old.example.com" {
		t.Errorf("parameters = %v, want the old StorageClass untouched", got.Parameters)
	}
}

// reconcileStorageClassDeleteFunc surfaces an in-use wait as the Ready
// condition's InUse reason, not a plain reconcile failure, and asks the
// caller to requeue rather than giving up.
func TestReconcileStorageClassDeleteFuncReportsInUseReason(t *testing.T) {
	ctx := context.Background()
	sc := &storagev1.StorageClass{
		ObjectMeta:  metav1.ObjectMeta{Name: testNSCName, Finalizers: []string{NFSStorageClassControllerFinalizerName}},
		Provisioner: NFSStorageClassProvisioner,
	}
	pv := boundPVUsing("pv-1", sc.Name)
	now := metav1.Now()
	nsc := &v1alpha1.NFSStorageClass{
		ObjectMeta: metav1.ObjectMeta{
			Name:              testNSCName,
			Finalizers:        []string{NFSStorageClassControllerFinalizerName},
			DeletionTimestamp: &now,
		},
	}
	cl := newInUseTestClient(t, sc, pv, nsc)

	shouldRequeue, err := reconcileStorageClassDeleteFunc(ctx, cl, cl, nil, logger.NewNop(), sc, nsc)
	if !shouldRequeue {
		t.Error("shouldRequeue = false, want true while the StorageClass is still in use")
	}
	if !inuse.IsInUse(err) {
		t.Errorf("err = %v, want an *inuse.Error", err)
	}

	got := &v1alpha1.NFSStorageClass{}
	if err := cl.Get(ctx, client.ObjectKey{Name: testNSCName}, got); err != nil {
		t.Fatalf("getting the NFSStorageClass: %v", err)
	}
	ready := conditions.Get(got.Status.Conditions, v1alpha1.ConditionTypeReady)
	if ready == nil {
		t.Fatal("no Ready condition was written")
	}
	if ready.Reason != conditions.ReasonInUse {
		t.Errorf("Ready.Reason = %q, want %q", ready.Reason, conditions.ReasonInUse)
	}
	if len(got.Finalizers) != 1 {
		t.Errorf("finalizers = %v, want the NFSStorageClass's own finalizer kept", got.Finalizers)
	}
}

// checkSecretUsage must not clear a Secret still named as a PersistentVolume's
// provisioner-deletion-secret: a later DeleteVolume call needs it.
func TestCheckSecretUsageBlocksOnPersistentVolumeInUse(t *testing.T) {
	ctx := context.Background()
	pv := boundPVUsingSecretForDeletion("pv-1", testInUseControllerNamespace, SecretForMountOptionsPrefix+testNSCName)
	cl := newInUseTestClient(t, pv)

	err := checkSecretUsage(ctx, cl, testInUseControllerNamespace, SecretForMountOptionsPrefix+testNSCName)
	if err == nil {
		t.Fatal("checkSecretUsage succeeded for a Secret still used by a PersistentVolume")
	}
	if !inuse.IsInUse(err) {
		t.Errorf("err = %v, want an *inuse.Error", err)
	}
}

// checkSecretUsage proceeds once nothing uses the Secret.
func TestCheckSecretUsageSucceedsWhenUnused(t *testing.T) {
	ctx := context.Background()
	cl := newInUseTestClient(t)

	if err := checkSecretUsage(ctx, cl, testInUseControllerNamespace, SecretForMountOptionsPrefix+testNSCName); err != nil {
		t.Fatalf("checkSecretUsage: %v", err)
	}
}

// reconcileSecretDeleteFunc must leave the mount-options Secret, its
// finalizer and the NFSStorageClass's own finalizer untouched while a
// PersistentVolume still names the Secret for its own deletion.
func TestReconcileSecretDeleteFuncBlocksOnPersistentVolumeInUse(t *testing.T) {
	ctx := context.Background()
	secretName := SecretForMountOptionsPrefix + testNSCName
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:       secretName,
			Namespace:  testInUseControllerNamespace,
			Finalizers: []string{NFSStorageClassControllerFinalizerName},
		},
	}
	pv := boundPVUsingSecretForDeletion("pv-1", testInUseControllerNamespace, secretName)
	now := metav1.Now()
	nsc := &v1alpha1.NFSStorageClass{
		ObjectMeta: metav1.ObjectMeta{
			Name:              testNSCName,
			Finalizers:        []string{NFSStorageClassControllerFinalizerName},
			DeletionTimestamp: &now,
		},
	}
	cl := newInUseTestClient(t, secret, pv, nsc)

	secretList := &corev1.SecretList{Items: []corev1.Secret{*secret}}
	shouldRequeue, err := reconcileSecretDeleteFunc(ctx, cl, cl, nil, logger.NewNop(), secretList, nsc)
	if !shouldRequeue {
		t.Error("shouldRequeue = false, want true while the Secret is still in use")
	}
	if !inuse.IsInUse(err) {
		t.Errorf("err = %v, want an *inuse.Error", err)
	}

	gotSecret := &corev1.Secret{}
	if err := cl.Get(ctx, client.ObjectKey{Namespace: testInUseControllerNamespace, Name: secretName}, gotSecret); err != nil {
		t.Fatalf("getting the Secret: %v", err)
	}
	if len(gotSecret.Finalizers) != 1 {
		t.Errorf("Secret finalizers = %v, want the Secret untouched", gotSecret.Finalizers)
	}

	gotNSC := &v1alpha1.NFSStorageClass{}
	if err := cl.Get(ctx, client.ObjectKey{Name: testNSCName}, gotNSC); err != nil {
		t.Fatalf("getting the NFSStorageClass: %v", err)
	}
	if len(gotNSC.Finalizers) != 1 {
		t.Errorf("NFSStorageClass finalizers = %v, want it kept until the Secret can be deleted", gotNSC.Finalizers)
	}
	ready := conditions.Get(gotNSC.Status.Conditions, v1alpha1.ConditionTypeReady)
	if ready == nil {
		t.Fatal("no Ready condition was written")
	}
	if ready.Reason != conditions.ReasonInUse {
		t.Errorf("Ready.Reason = %q, want %q", ready.Reason, conditions.ReasonInUse)
	}
}
