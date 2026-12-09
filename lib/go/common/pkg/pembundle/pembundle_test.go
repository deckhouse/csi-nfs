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

package pembundle

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"
)

type testCertificate struct {
	pem    string
	key    *ecdsa.PrivateKey
	keyPEM string
}

func newCertificate(t *testing.T, name string, isCA bool) testCertificate {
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
		BasicConstraintsValid: true,
		IsCA:                  isCA,
	}
	if isCA {
		template.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature
	} else {
		template.KeyUsage = x509.KeyUsageDigitalSignature
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return testCertificate{
		pem:    string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		key:    key,
		keyPEM: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})),
	}
}

func sfValidateCA(data string, now time.Time) (int, error) {
	rest := []byte(data)
	count := 0
	for {
		block, next := pem.Decode(rest)
		if block == nil {
			if len(bytes.TrimSpace(rest)) != 0 {
				return 0, errors.New("input contains non-PEM data")
			}
			break
		}
		if block.Type != "CERTIFICATE" {
			return 0, fmt.Errorf("unexpected PEM block %q", block.Type)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return 0, fmt.Errorf("parse certificate: %w", err)
		}
		isCA := cert.IsCA && cert.BasicConstraintsValid && cert.KeyUsage&x509.KeyUsageCertSign != 0
		selfSigned := bytes.Equal(cert.RawIssuer, cert.RawSubject) && cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) == nil
		if !isCA && !selfSigned {
			return 0, errors.New("neither a CA nor self-signed")
		}
		if now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) {
			return 0, errors.New("not currently valid")
		}
		count++
		rest = next
	}
	if count == 0 {
		return 0, errors.New("no certificates found")
	}
	return count, nil
}

func glue(first, second string) string {
	return strings.TrimRight(first, "\n") + "," + second
}

func indentEnd(s string) string {
	return strings.ReplaceAll(s, "\n-----END ", "\n    -----END ")
}

func keyBodyLines(keyPEM string) []string {
	var lines []string
	for _, line := range strings.Split(keyPEM, "\n") {
		if line != "" && !strings.HasPrefix(line, "-----") {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestNormalizeCertificates(t *testing.T) {
	a, b := newCertificate(t, "ca-a", true), newCertificate(t, "ca-b", true)
	pa, pb := a.pem, b.pem
	trimmed := func(s string) string { return strings.TrimRight(s, "\n") }
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	brokenBody := strings.Replace(pa, "\n", "\n!!!", 2)
	notACertificate := "-----BEGIN CERTIFICATE-----\n" + base64.StdEncoding.EncodeToString([]byte("not a certificate")) + "\n-----END CERTIFICATE-----\n"
	emptyCertificate := "-----BEGIN CERTIFICATE-----\n-----END CERTIFICATE-----\n"
	emptyKey := "-----BEGIN " + "PRIVATE KEY-----\n-----END PRIVATE KEY-----\n"
	placeholder := InvalidDataPlaceholder + "\n"

	tests := []struct {
		name    string
		input   string
		want    string
		wantOK  bool
		wantSF  string
		sfCount int
	}{
		{name: "single", input: pa, want: pa, wantOK: true, sfCount: 1},
		{name: "chain", input: pa + pb, want: pa + pb, wantOK: true, sfCount: 2},
		{name: "blank line between", input: pa + "\n\n" + pb, want: pa + pb, wantOK: true, sfCount: 2},
		{name: "no trailing newline", input: trimmed(pa) + "\n" + trimmed(pb), want: pa + pb, wantOK: true, sfCount: 2},
		{name: "comma glued", input: glue(pa, pb), want: pa + pb, wantOK: true, sfCount: 2},
		{name: "comma glued with indented END", input: glue(indentEnd(pa), pb), want: pa + pb, wantOK: true, sfCount: 2},
		{name: "comma glued both sides", input: trimmed(pa) + "," + trimmed(pb), want: pa + pb, wantOK: true, sfCount: 2},
		{name: "comma glued with itself", input: glue(pa, pa), want: pa + pa, wantOK: true, sfCount: 2},
		{name: "indented lines", input: "    " + strings.ReplaceAll(trimmed(pa), "\n", "\n    ") + "\n", want: pa, wantOK: true, sfCount: 1},
		{name: "BOM before BEGIN", input: "\ufeff" + pa, want: pa, wantOK: true, sfCount: 1},
		{name: "BOM between", input: pa + "\ufeff" + pb, want: pa + pb, wantOK: true, sfCount: 2},
		{name: "CRLF", input: crlf(pa + pb), want: pa + pb, wantOK: true, sfCount: 2},
		{name: "text before", input: "# my ca\nsubject: ca-a\n" + pa, want: pa, wantOK: true, sfCount: 1},
		{name: "text between", input: pa + "ca-b follows\n" + pb, want: pa + pb, wantOK: true, sfCount: 2},
		{name: "text after", input: pa + "trailing text\n", want: pa, wantOK: true, sfCount: 1},
		{name: "NUL after", input: pa + "\x00", want: pa, wantOK: true, sfCount: 1},
		{name: "NUL after chain", input: pa + pb + "\x00\x00", want: pa + pb, wantOK: true, sfCount: 2},
		{name: "stray END in text", input: pa + "-----END CERTIFICATE-----\n", want: pa, wantOK: true, sfCount: 1},

		{name: "empty", input: "", want: "", wantSF: "no certificates found"},
		{name: "whitespace only", input: " \n\t\n", want: "", wantSF: "no certificates found"},
		{name: "garbage only", input: "not a certificate at all", want: placeholder, wantSF: "input contains non-PEM data"},
		{name: "private key after", input: pa + a.keyPEM, want: pa + emptyKey, wantSF: `unexpected PEM block "PRIVATE KEY"`},
		{name: "private key before", input: a.keyPEM + pa, want: emptyKey + pa, wantSF: `unexpected PEM block "PRIVATE KEY"`},
		{name: "private key between, glued", input: glue(glue(pa, a.keyPEM), pb), want: pa + emptyKey + pb + placeholder, wantSF: `unexpected PEM block "PRIVATE KEY"`},
		{name: "private key only", input: a.keyPEM, want: emptyKey, wantSF: `unexpected PEM block "PRIVATE KEY"`},
		{name: "unterminated private key", input: pa + strings.SplitAfter(a.keyPEM, "\n")[0] + strings.SplitAfter(a.keyPEM, "\n")[1], want: pa + emptyKey, wantSF: `unexpected PEM block "PRIVATE KEY"`},
		{name: "invalid base64 body", input: brokenBody, want: emptyCertificate, wantSF: "parse certificate"},
		{name: "valid and invalid base64", input: pa + brokenBody, want: pa + emptyCertificate, wantSF: "parse certificate"},
		{name: "not a certificate body", input: pa + notACertificate, want: pa + emptyCertificate, wantSF: "parse certificate"},
		{name: "unterminated certificate", input: strings.TrimSuffix(trimmed(pa), "-----END CERTIFICATE-----"), want: emptyCertificate, wantSF: "parse certificate"},
		{name: "unterminated before a certificate", input: strings.TrimSuffix(trimmed(pa), "-----END CERTIFICATE-----") + pb, want: emptyCertificate + pb, wantSF: "parse certificate"},
		{name: "broken BEGIN line before a certificate", input: "-----BEGIN CERTIFICATE\n" + pb, want: pb + placeholder, wantSF: "input contains non-PEM data"},
	}

	now := time.Now()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := NormalizeCertificates([]byte(tt.input))
			if string(got) != tt.want || ok != tt.wantOK {
				t.Fatalf("NormalizeCertificates() = %q, %v, want %q, %v", got, ok, tt.want, tt.wantOK)
			}
			count, err := sfValidateCA(string(got), now)
			if tt.wantOK {
				if err != nil || count != tt.sfCount {
					t.Fatalf("storage-foundation would reject the result or see %d certificates instead of %d: %v", count, tt.sfCount, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantSF) {
				t.Fatalf("storage-foundation verdict = %v, want %q", err, tt.wantSF)
			}
			for _, line := range keyBodyLines(a.keyPEM) {
				if bytes.Contains(got, []byte(line)) {
					t.Fatalf("the result holds a line of the private key: %q", got)
				}
			}
		})
	}
}

func TestNormalizeCertificatesNeverCopiesNonCertificateData(t *testing.T) {
	a := newCertificate(t, "ca-a", true)
	secret := "s3cr3t-token-value"
	der, err := x509.MarshalPKCS8PrivateKey(a.key)
	if err != nil {
		t.Fatal(err)
	}
	inputs := []string{
		a.pem + a.keyPEM,
		glue(a.keyPEM, a.pem),
		a.pem + "password: " + secret + "\n" + a.keyPEM,
		secret,
		"-----BEGIN CERTIFICATE-----\n" + secret + "\n-----END CERTIFICATE-----\n",
		"-----BEGIN " + "RSA PRIVATE KEY-----\n" + base64.StdEncoding.EncodeToString(der) + "\n-----END PRIVATE KEY-----\n" + a.pem,
	}
	for i, input := range inputs {
		got, ok := NormalizeCertificates([]byte(input))
		if ok {
			t.Fatalf("input %d accepted", i)
		}
		if bytes.Contains(got, []byte(secret)) || bytes.Contains(got, der) || bytes.Contains(got, []byte(base64.StdEncoding.EncodeToString(der)[:32])) {
			t.Fatalf("input %d: the result holds non-certificate data: %q", i, got)
		}
		for _, line := range keyBodyLines(a.keyPEM) {
			if bytes.Contains(got, []byte(line)) {
				t.Fatalf("input %d: the result holds a line of the private key: %q", i, got)
			}
		}
	}
}

func TestCertificates(t *testing.T) {
	a, b := newCertificate(t, "ca-a", true), newCertificate(t, "ca-b", true)
	input := glue(indentEnd(a.pem), "\ufeff"+a.keyPEM+"-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"+strings.ReplaceAll(b.pem, "\n", "\r\n"))
	var names []string
	for _, cert := range Certificates([]byte(input)) {
		names = append(names, cert.Subject.CommonName)
	}
	if strings.Join(names, ",") != "ca-a,ca-b" {
		t.Fatalf("Certificates() = %v, want every certificate that parses, in order", names)
	}
	if certs := Certificates([]byte("no certificate here")); len(certs) != 0 {
		t.Fatalf("Certificates() of text = %v", certs)
	}
}

func TestNormalizePrivateKey(t *testing.T) {
	client := newCertificate(t, "client", false)
	ecDER, err := x509.MarshalECPrivateKey(client.key)
	if err != nil {
		t.Fatal(err)
	}
	ecPEM := string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: ecDER}))
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)}))

	tests := []struct {
		name   string
		input  string
		want   string
		wantOK bool
	}{
		{name: "PKCS8", input: client.keyPEM, want: client.keyPEM, wantOK: true},
		{name: "EC", input: ecPEM, want: ecPEM, wantOK: true},
		{name: "RSA", input: rsaPEM, want: rsaPEM, wantOK: true},
		{name: "comma after", input: strings.TrimRight(ecPEM, "\n") + ",", want: ecPEM, wantOK: true},
		{name: "indented", input: "  " + strings.ReplaceAll(strings.TrimRight(ecPEM, "\n"), "\n", "\n  "), want: ecPEM, wantOK: true},
		{name: "BOM and CRLF", input: "\ufeff" + strings.ReplaceAll(client.keyPEM, "\n", "\r\n"), want: client.keyPEM, wantOK: true},
		{name: "with a certificate", input: client.pem + client.keyPEM, want: client.keyPEM, wantOK: true},
		{name: "two keys", input: client.keyPEM + ecPEM},
		{name: "unterminated", input: strings.TrimSuffix(strings.TrimRight(ecPEM, "\n"), "-----END EC PRIVATE KEY-----")},
		{name: "not a key", input: "-----BEGIN " + "PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"},
		{name: "encrypted", input: strings.ReplaceAll(client.keyPEM, "PRIVATE KEY", "ENCRYPTED PRIVATE KEY")},
		{name: "empty", input: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := NormalizePrivateKey([]byte(tt.input))
			if string(got) != tt.want || ok != tt.wantOK {
				t.Fatalf("NormalizePrivateKey() = %q, %v, want %q, %v", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestNormalizedIdentityLoads(t *testing.T) {
	client := newCertificate(t, "client", false)
	issuer := newCertificate(t, "issuer", true)
	chain := glue(indentEnd(client.pem), issuer.pem)
	key := "\ufeff" + strings.ReplaceAll(strings.TrimRight(client.keyPEM, "\n"), "\n", "\r\n  ") + ","

	if _, err := tls.X509KeyPair([]byte(chain), []byte(key)); err == nil {
		t.Fatal("tls.X509KeyPair accepts the raw input, the test proves nothing")
	}
	certPEM, ok := NormalizeCertificates([]byte(chain))
	if !ok {
		t.Fatal("the chain is not normalized")
	}
	keyPEM, ok := NormalizePrivateKey([]byte(key))
	if !ok {
		t.Fatal("the key is not normalized")
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	if len(pair.Certificate) != 2 {
		t.Fatalf("the identity holds %d certificates, want the leaf and its issuer", len(pair.Certificate))
	}
}
