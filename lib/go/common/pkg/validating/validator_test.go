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

package validating

import (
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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	cn "github.com/deckhouse/csi-nfs/api/v1alpha1"
	feature "github.com/deckhouse/csi-nfs/lib/go/common/pkg/feature"
	d8commonapi "github.com/deckhouse/sds-common-lib/api/v1alpha1"
)

func caPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func moduleConfig(settings map[string]any) *d8commonapi.ModuleConfig {
	return &d8commonapi.ModuleConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "csi-nfs"},
		Spec:       d8commonapi.ModuleConfigSpec{Settings: settings},
	}
}

func tlsClass(ca string) *cn.NFSStorageClass {
	nsc := &cn.NFSStorageClass{
		ObjectMeta: metav1.ObjectMeta{Name: "secure"},
		Spec: cn.NFSStorageClassSpec{
			Connection: &cn.NFSStorageClassConnection{Host: "10.0.0.1", Share: "/", NFSVersion: "4.1", Tls: true},
		},
	}
	if ca != "" {
		nsc.Spec.TLSParameters = &cn.NFSStorageClassTLSParameters{CA: ca}
	}
	return nsc
}

func TestValidateCA(t *testing.T) {
	ca := caPEM(t)
	other := caPEM(t)
	glued := strings.TrimRight(string(ca), "\n") + "," + string(other)
	indented := strings.Replace(string(ca), "-----END", "    -----END", 1)
	for name, value := range map[string]string{
		"two CAs":          string(ca) + string(other),
		"glued by a comma": glued,
		"an indented END":  indented,
		"a BOM":            "\ufeff" + string(ca),
		"a CA and garbage": string(ca) + "trailing",
	} {
		if err := ValidateCA(base64.StdEncoding.EncodeToString([]byte(value))); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}

	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: []byte("key")})
	brokenCert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("x")})
	for name, value := range map[string]string{
		"not Base64":              "%%%",
		"empty":                   "",
		"not PEM":                 base64.StdEncoding.EncodeToString([]byte("hello")),
		"a key":                   base64.StdEncoding.EncodeToString(keyPEM),
		"a CA and a key":          base64.StdEncoding.EncodeToString(append(append([]byte{}, ca...), keyPEM...)),
		"a broken PEM cert":       base64.StdEncoding.EncodeToString(brokenCert),
		"a CA and a broken cert":  base64.StdEncoding.EncodeToString(append(append([]byte{}, ca...), brokenCert...)),
		"a broken BEGIN and a CA": base64.StdEncoding.EncodeToString([]byte("-----BEGIN broken\n" + string(ca))),
	} {
		if err := ValidateCA(value); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestClassCA(t *testing.T) {
	ca := base64.StdEncoding.EncodeToString(caPEM(t))
	noTLS := moduleConfig(map[string]any{})

	err := ValidateNFSStorageClass(noTLS, tlsClass(ca))
	if !feature.TLSEnabled() {
		if err == nil {
			t.Fatal("an edition without TLS accepts a class with TLS")
		}
		return
	}
	if err != nil {
		t.Fatalf("a class with its own CA needs tlsParameters of the module: %v", err)
	}

	if err := ValidateNFSStorageClass(noTLS, tlsClass("")); err == nil || !strings.Contains(err.Error(), "no tlsParameters.ca of its own") {
		t.Fatalf("a class with TLS and no CA anywhere is accepted: %v", err)
	}
	if err := ValidateNFSStorageClass(moduleConfig(map[string]any{"tlsParameters": map[string]any{"ca": ca}}), tlsClass("")); err != nil {
		t.Fatalf("a class with TLS and the CA of the module is refused: %v", err)
	}
	if err := ValidateNFSStorageClass(noTLS, tlsClass(base64.StdEncoding.EncodeToString([]byte("hello")))); err == nil {
		t.Fatal("a class with a CA that is not a certificate is accepted")
	}

	mtls := tlsClass(ca)
	mtls.Spec.Connection.Mtls = true
	if err := ValidateNFSStorageClass(noTLS, mtls); err != nil {
		t.Fatalf("mtls with the client certificate the module issues is refused: %v", err)
	}
	halfPair := moduleConfig(map[string]any{"tlsParameters": map[string]any{"mtls": map[string]any{"clientCert": ca}}})
	if err := ValidateNFSStorageClass(halfPair, mtls); err == nil || !strings.Contains(err.Error(), "only one of clientCert and clientKey") {
		t.Fatalf("mtls with a client certificate and no key is accepted: %v", err)
	}
	fullPair := moduleConfig(map[string]any{"tlsParameters": map[string]any{"mtls": map[string]any{"clientCert": ca, "clientKey": ca}}})
	if err := ValidateNFSStorageClass(fullPair, mtls); err != nil {
		t.Fatalf("mtls with the client certificate of the module is refused: %v", err)
	}
}
