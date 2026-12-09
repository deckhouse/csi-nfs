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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clientgotesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/deckhouse/csi-nfs/api/v1alpha1"
	"github.com/deckhouse/csi-nfs/lib/go/common/pkg/pembundle"
	d8commonapi "github.com/deckhouse/sds-common-lib/api/v1alpha1"
	"github.com/deckhouse/sds-common-lib/logger"
)

func TestTrustedCAPublisherCreatesSources(t *testing.T) {
	scheme := publisherScheme(t)
	moduleCAPEM, _ := publisherTestCertificate(t, "module-ca")
	classCAPEM, _ := publisherTestCertificate(t, "class-ca")
	handover := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: tlsHandoverConfigMapName, Namespace: "d8-csi-nfs", UID: "handover-1"},
		Data:       map[string]string{tlsHandoverProtocolKey: tlsHandoverProtocolV1},
	}
	moduleConfig := &d8commonapi.ModuleConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "csi-nfs", UID: "module-1", Generation: 7},
		Spec: d8commonapi.ModuleConfigSpec{Settings: d8commonapi.SettingsValues{
			"tlsParameters": map[string]interface{}{"ca": base64.StdEncoding.EncodeToString([]byte(moduleCAPEM))},
		}},
	}
	class := &v1alpha1.NFSStorageClass{
		ObjectMeta: metav1.ObjectMeta{Name: "class-a", UID: "class-1", Generation: 3},
		Spec: v1alpha1.NFSStorageClassSpec{
			TLSParameters: &v1alpha1.NFSStorageClassTLSParameters{CA: base64.StdEncoding.EncodeToString([]byte(classCAPEM))},
		},
	}
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(handover, moduleConfig, class).Build()
	dyn := publisherDynamicClient()
	publisher := RunTrustedCAPublisher(reader, dyn, "d8-csi-nfs", logger.NewNop())
	publisher.interval = time.Hour

	if err := publisher.reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	module, err := dyn.Resource(trustedCAGVR).Get(context.Background(), trustedCAModuleName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get module KernelTrustedCA: %v", err)
	}
	assertTrustedCA(t, module, moduleCAPEM, "ModuleConfig", "csi-nfs", "module-1", "handover-1")

	classTCA, err := dyn.Resource(trustedCAGVR).Get(context.Background(), nscTrustedCAName("class-a"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get class KernelTrustedCA: %v", err)
	}
	assertTrustedCA(t, classTCA, classCAPEM, "NFSStorageClass", "class-a", "class-1", "handover-1")
}

func TestTrustedCAPublisherPrunesSourcesWithoutHandover(t *testing.T) {
	scheme := publisherScheme(t)
	reader := fake.NewClientBuilder().WithScheme(scheme).Build()
	stale := trustedCAObject(trustedCASource{
		name: trustedCAModuleName, ca: "old", kind: "ModuleConfig", apiVersion: "deckhouse.io/v1alpha1",
		sourceName: "csi-nfs", uid: "old-module", generation: 1,
	}, "old-handover")
	dyn := publisherDynamicClient(stale)
	publisher := RunTrustedCAPublisher(reader, dyn, "d8-csi-nfs", logger.NewNop())

	if err := publisher.reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	list, err := dyn.Resource(trustedCAGVR).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list KernelTrustedCA: %v", err)
	}
	if len(list.Items) != 0 {
		t.Fatalf("expected stale KernelTrustedCA to be deleted, got %d", len(list.Items))
	}
}

func TestTrustedCAPublisherDoesNotAdoptConflictingObject(t *testing.T) {
	scheme := publisherScheme(t)
	handover := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: tlsHandoverConfigMapName, Namespace: "d8-csi-nfs", UID: "handover-1"},
		Data:       map[string]string{tlsHandoverProtocolKey: tlsHandoverProtocolV1},
	}
	moduleConfig := &d8commonapi.ModuleConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "csi-nfs", UID: "module-1", Generation: 1},
		Spec: d8commonapi.ModuleConfigSpec{Settings: d8commonapi.SettingsValues{
			"tlsParameters": map[string]interface{}{"ca": base64.StdEncoding.EncodeToString([]byte("module-ca"))},
		}},
	}
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(handover, moduleConfig).Build()
	conflict := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": trustedCAGVR.Group + "/" + trustedCAGVR.Version,
		"kind":       "KernelTrustedCA", "metadata": map[string]interface{}{"name": trustedCAModuleName},
		"spec": map[string]interface{}{"ca": "somebody-else"},
	}}
	dyn := publisherDynamicClient(conflict)
	publisher := RunTrustedCAPublisher(reader, dyn, "d8-csi-nfs", logger.NewNop())

	if err := publisher.reconcile(context.Background()); err == nil {
		t.Fatal("expected ownership conflict")
	}
	got, err := dyn.Resource(trustedCAGVR).Get(context.Background(), trustedCAModuleName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get conflicting KernelTrustedCA: %v", err)
	}
	ca, _, _ := unstructured.NestedString(got.Object, "spec", "ca")
	if ca != "somebody-else" {
		t.Fatalf("conflicting KernelTrustedCA was modified: %q", ca)
	}
}

func TestTrustedCAPublisherAllowsMissingCRD(t *testing.T) {
	scheme := publisherScheme(t)
	reader := fake.NewClientBuilder().WithScheme(scheme).Build()
	dyn := publisherDynamicClient()
	dyn.PrependReactor("list", "kerneltrustedcas", func(clientgotesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(
			schema.GroupResource{Group: trustedCAGVR.Group, Resource: trustedCAGVR.Resource}, "",
		)
	})
	publisher := RunTrustedCAPublisher(reader, dyn, "d8-csi-nfs", logger.NewNop())

	if err := publisher.reconcile(context.Background()); err != nil {
		t.Fatalf("F0 without the KernelTrustedCA CRD must be accepted: %v", err)
	}
}

func TestDecodeCA(t *testing.T) {
	caPEM, keyPEM := publisherTestCertificate(t, "ca")
	glued := strings.Replace(caPEM, "\n-----END CERTIFICATE-----\n", "\n   -----END CERTIFICATE-----,", 1) + caPEM
	if got, want := decodeCA(base64.StdEncoding.EncodeToString([]byte(glued))), caPEM+caPEM; got != want {
		t.Fatalf("decodeCA() of a glued bundle = %q, want %q", got, want)
	}

	got := decodeCA(base64.StdEncoding.EncodeToString([]byte(caPEM + keyPEM)))
	if !strings.HasPrefix(got, caPEM) || !strings.Contains(got, "-----BEGIN "+"EC PRIVATE KEY-----\n-----END EC PRIVATE KEY-----\n") {
		t.Fatalf("decodeCA() of a bundle with a key = %q, want the certificate and an empty key block", got)
	}
	for _, line := range strings.Split(keyPEM, "\n") {
		if line != "" && !strings.HasPrefix(line, "-----") && strings.Contains(got, line) {
			t.Fatalf("decodeCA() publishes the private key: %q", got)
		}
	}

	if got := decodeCA("not base64!"); got != pembundle.InvalidDataPlaceholder+"\n" {
		t.Fatalf("decodeCA() of invalid Base64 = %q, want the placeholder", got)
	}
}

func publisherTestCertificate(t *testing.T, name string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(now.UnixNano()),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
}

func publisherScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, v1alpha1.AddToScheme, d8commonapi.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatalf("add to scheme: %v", err)
		}
	}
	return scheme
}

func publisherDynamicClient(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(), map[schema.GroupVersionResource]string{trustedCAGVR: "KernelTrustedCAList"}, objects...,
	)
}

func assertTrustedCA(
	t *testing.T,
	object *unstructured.Unstructured,
	ca, kind, name string,
	uid types.UID,
	handoverUID types.UID,
) {
	t.Helper()
	gotCA, found, err := unstructured.NestedString(object.Object, "spec", "ca")
	if err != nil || !found || gotCA != ca {
		t.Fatalf("unexpected spec.ca: found=%t value=%q err=%v", found, gotCA, err)
	}
	annotations := object.GetAnnotations()
	if annotations[sourceKindAnnotation] != kind || annotations[sourceNameAnnotation] != name ||
		annotations[sourceUIDAnnotation] != string(uid) || annotations[handoverUIDAnnotation] != string(handoverUID) {
		t.Fatalf("unexpected source annotations: %#v", annotations)
	}
}
