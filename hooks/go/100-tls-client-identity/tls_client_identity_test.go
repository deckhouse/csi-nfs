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

package tlsclientidentity

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func certOf(t *testing.T, s string) *x509.Certificate {
	t.Helper()
	b, _ := pem.Decode([]byte(s))
	if b == nil {
		t.Fatal("no PEM")
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestEnsureIssuesAClientCertificateOpenSSLAccepts(t *testing.T) {
	now := time.Date(2026, 11, 5, 18, 0, 0, 0, time.UTC)
	id, err := Ensure(Identity{}, now)
	if err != nil {
		t.Fatal(err)
	}
	ca, crt := certOf(t, id.CA), certOf(t, id.Crt)
	if crt.Subject.String() == crt.Issuer.String() {
		t.Fatalf("the certificate is its own issuer by name, and OpenSSL takes it for a self-signed one: %s", crt.Subject)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	if _, err := crt.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Fatalf("the client certificate does not verify by its CA for client auth: %v", err)
	}
	if dir := os.Getenv("CLIENT_IDENTITY_DUMP"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, "ca.pem"), []byte(id.CA), 0o600)
		_ = os.WriteFile(filepath.Join(dir, "client.pem"), []byte(id.Crt), 0o600)
	}

	again, err := Ensure(id, now.Add(24*time.Hour))
	if err != nil || again != id {
		t.Fatalf("a valid identity is issued again: %v", err)
	}

	renewed, err := Ensure(id, crt.NotAfter.Add(-renewBefore).Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if renewed.Crt == id.Crt {
		t.Fatal("a certificate due for renewal is kept")
	}
	if certOf(t, renewed.Crt).CheckSignatureFrom(ca) != nil {
		t.Fatal("a renewed certificate is not signed by the CA the servers trust")
	}
	if certOf(t, renewed.Crt).NotAfter.After(ca.NotAfter) {
		t.Fatal("a renewed certificate outlives its CA")
	}

	newCA, err := Ensure(id, ca.NotAfter.Add(-renewBefore).Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if newCA.CA == id.CA {
		t.Fatal("a CA due for renewal is kept")
	}
}

func TestEnsureReplacesABrokenIdentity(t *testing.T) {
	now := time.Date(2026, 11, 5, 18, 0, 0, 0, time.UTC)
	id, err := Ensure(Identity{}, now)
	if err != nil {
		t.Fatal(err)
	}
	other, err := Ensure(Identity{}, now)
	if err != nil {
		t.Fatal(err)
	}
	foreign := id
	foreign.Crt, foreign.Key = other.Crt, other.Key
	fixed, err := Ensure(foreign, now)
	if err != nil {
		t.Fatal(err)
	}
	if fixed.CA != id.CA || certOf(t, fixed.Crt).CheckSignatureFrom(certOf(t, id.CA)) != nil {
		t.Fatal("a certificate of another CA is kept, or the CA is replaced for it")
	}
	if broken, err := Ensure(Identity{CA: "garbage"}, now); err != nil || certOf(t, broken.CA) == nil {
		t.Fatalf("an unreadable CA is not replaced: %v", err)
	}
}

func TestUserNormalizesTheIdentity(t *testing.T) {
	id, err := Ensure(Identity{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	chain := id.Crt + id.CA
	trimmed := func(s string) string { return strings.TrimRight(s, "\n") }
	glued := trimmed(id.Crt) + "," + id.CA
	indented := func(s string) string { return "  " + strings.ReplaceAll(trimmed(s), "\n", "\n  ") + "\n" }
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

	tests := []struct {
		name string
		crt  string
		key  string
	}{
		{name: "clean", crt: chain, key: id.Key},
		{name: "comma glued", crt: glued, key: trimmed(id.Key) + ","},
		{name: "indented END", crt: strings.Replace(chain, "\n-----END ", "\n    -----END ", 1), key: strings.Replace(id.Key, "\n-----END ", "\n    -----END ", 1)},
		{name: "indented", crt: indented(id.Crt) + indented(id.CA), key: indented(id.Key)},
		{name: "BOM", crt: "\ufeff" + glued, key: "\ufeff" + id.Key},
		{name: "CRLF", crt: crlf(glued), key: crlf(id.Key)},
		{name: "text around", crt: "leaf:\n" + id.Crt + "issuer:\n" + id.CA + "\x00", key: "key:\n" + id.Key + "\x00"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			user := User(b64(tt.crt), b64(tt.key))
			if user.Crt != chain || user.Key != id.Key {
				t.Fatalf("User() = %q, %q, want the chain and the key as clean PEM", user.Crt, user.Key)
			}
			pair, err := tls.X509KeyPair([]byte(user.Crt), []byte(user.Key))
			if err != nil {
				t.Fatalf("storage-foundation would not load the identity: %v", err)
			}
			if len(pair.Certificate) != 2 {
				t.Fatalf("the identity holds %d certificates, want the leaf and its issuer", len(pair.Certificate))
			}
		})
	}
}

func TestUserPassesWhatItCannotReadThrough(t *testing.T) {
	id, err := Ensure(Identity{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

	if user := User("", b64(id.Key)); user != (UserIdentity{}) {
		t.Fatalf("an identity without a certificate is set: %+v", user)
	}
	if user := User(b64(id.Crt), ""); user != (UserIdentity{}) {
		t.Fatalf("an identity without a key is set: %+v", user)
	}

	crtWithKey := id.Crt + id.Key
	twoKeys := id.Key + id.CAKey
	user := User(b64(crtWithKey), b64(twoKeys))
	if user.Crt != crtWithKey || user.Key != twoKeys {
		t.Fatalf("User() = %q, %q, want the input passed through", user.Crt, user.Key)
	}
}
