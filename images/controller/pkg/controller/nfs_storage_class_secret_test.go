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
	apiruntime "k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/deckhouse/csi-nfs/api/v1alpha1"
	"github.com/deckhouse/sds-common-lib/logger"
)

// A Secret an earlier pass already wrote is left untouched: the API server
// folds StringData into Data and never returns StringData on a read, so
// comparing a freshly read Secret's (always empty) StringData against a newly
// built one's found a difference on every pass and rewrote the Secret
// whether or not its actual content had changed.
func TestSecretUnchangedPassLeavesResourceVersionAlone(t *testing.T) {
	const controllerNamespace = "d8-csi-nfs"
	ctx := context.Background()

	nsc := &v1alpha1.NFSStorageClass{
		ObjectMeta: metav1.ObjectMeta{Name: testNSCName},
		Spec: v1alpha1.NFSStorageClassSpec{
			Connection: &v1alpha1.NFSStorageClassConnection{
				Host: "nfs.example.com", Share: "/export", NFSVersion: "4.1",
			},
			ReclaimPolicy:     "Delete",
			VolumeBindingMode: "Immediate",
		},
	}

	built := configureSecret(nsc, controllerNamespace)
	// What the API server actually stores: StringData folded into Data, and
	// StringData cleared, same as after any real Secret write.
	existing := built.DeepCopy()
	existing.Data = map[string][]byte{}
	for k, v := range built.StringData {
		existing.Data[k] = []byte(v)
	}
	existing.StringData = nil

	scheme := apiruntime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("adding scheme: %v", err)
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing).Build()

	before := &corev1.Secret{}
	if err := cl.Get(ctx, client.ObjectKey{Namespace: controllerNamespace, Name: existing.Name}, before); err != nil {
		t.Fatalf("getting the Secret: %v", err)
	}

	secretList := &corev1.SecretList{}
	if err := cl.List(ctx, secretList, client.InNamespace(controllerNamespace)); err != nil {
		t.Fatalf("listing Secrets: %v", err)
	}

	log := logger.NewNop()
	reconcileType, err := IdentifyReconcileFuncForSecret(log, secretList, nsc, controllerNamespace)
	if err != nil {
		t.Fatalf("IdentifyReconcileFuncForSecret: %v", err)
	}

	switch reconcileType {
	case UpdateReconcile:
		if _, err := reconcileSecretUpdateFunc(ctx, cl, nil, log, secretList, nsc, controllerNamespace); err != nil {
			t.Fatalf("reconcileSecretUpdateFunc: %v", err)
		}
	case "":
		// Nothing to do, as expected for an unchanged Secret.
	default:
		t.Fatalf("reconcile type = %q, want none or %q for an unchanged Secret", reconcileType, UpdateReconcile)
	}

	after := &corev1.Secret{}
	if err := cl.Get(ctx, client.ObjectKey{Namespace: controllerNamespace, Name: existing.Name}, after); err != nil {
		t.Fatalf("getting the Secret: %v", err)
	}
	if after.ResourceVersion != before.ResourceVersion {
		t.Errorf("ResourceVersion changed from %q to %q on an unchanged pass (reconcile type was %q)", before.ResourceVersion, after.ResourceVersion, reconcileType)
	}
}
