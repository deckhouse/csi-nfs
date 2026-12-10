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
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
)

const InvalidDataPlaceholder = "invalid data omitted"

const (
	certificateType = "CERTIFICATE"
	beginPrefix     = "-----BEGIN "
)

var beginLine = regexp.MustCompile(`-----BEGIN ([^\r\n]*?)-----`)

var privateKeyParsers = map[string]func([]byte) error{
	"PRIVATE KEY": func(der []byte) error {
		_, err := x509.ParsePKCS8PrivateKey(der)
		return err
	},
	"EC PRIVATE KEY": func(der []byte) error {
		_, err := x509.ParseECPrivateKey(der)
		return err
	},
	"RSA PRIVATE KEY": func(der []byte) error {
		_, err := x509.ParsePKCS1PrivateKey(der)
		return err
	},
}

type segment struct {
	text     []byte
	label    string
	body     []byte
	block    bool
	complete bool
}

func scan(data []byte) []segment {
	var out []segment
	for len(data) > 0 {
		begin := beginLine.FindSubmatchIndex(data)
		if begin == nil {
			out = append(out, segment{text: data})
			break
		}
		if begin[0] > 0 {
			out = append(out, segment{text: data[:begin[0]]})
		}
		label := string(data[begin[2]:begin[3]])
		data = data[begin[1]:]
		end := []byte("-----END " + label + "-----")
		bodyEnd := bytes.Index(data, end)
		if next := beginLine.FindIndex(data); next != nil && (bodyEnd < 0 || next[0] < bodyEnd) {
			out = append(out, segment{label: label, block: true})
			data = data[next[0]:]
			continue
		}
		if bodyEnd < 0 {
			out = append(out, segment{label: label, block: true})
			break
		}
		out = append(out, segment{label: label, body: data[:bodyEnd], block: true, complete: true})
		data = data[bodyEnd+len(end):]
	}
	return out
}

func decodeBody(body []byte) ([]byte, error) {
	compact := make([]byte, 0, len(body))
	for _, c := range body {
		switch c {
		case ' ', '\t', '\r', '\n':
		default:
			compact = append(compact, c)
		}
	}
	return base64.StdEncoding.DecodeString(string(compact))
}

func (s segment) certificate() *x509.Certificate {
	if !s.complete || s.label != certificateType {
		return nil
	}
	der, err := decodeBody(s.body)
	if err != nil {
		return nil
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil
	}
	return cert
}

func Certificates(data []byte) []*x509.Certificate {
	var certs []*x509.Certificate
	for _, s := range scan(data) {
		if cert := s.certificate(); cert != nil {
			certs = append(certs, cert)
		}
	}
	return certs
}

// ValidateCA checks that data holds a CA bundle accepted by
// NormalizeCertificates, or a strict sequence of PEM certificates.
func ValidateCA(data []byte) error {
	if _, ok := NormalizeCertificates(data); ok {
		return nil
	}
	found := false
	for rest := data; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			if len(bytes.TrimSpace(rest)) > 0 {
				return errors.New("holds data that is not a PEM block")
			}
			break
		}
		if block.Type != certificateType {
			return fmt.Errorf("holds a PEM block of type %q, not a certificate", block.Type)
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return fmt.Errorf("holds a certificate that does not parse: %w", err)
		}
		found = true
	}
	if !found {
		return errors.New("holds no PEM certificate")
	}
	return errors.New("holds data that is not a PEM block")
}

func NormalizeCertificates(data []byte) ([]byte, bool) {
	var out bytes.Buffer
	valid, found, text := true, false, false
	for _, s := range scan(data) {
		if !s.block {
			if len(bytes.TrimSpace(s.text)) == 0 {
				continue
			}
			text = true
			if bytes.Contains(s.text, []byte(beginPrefix)) {
				valid = false
			}
			continue
		}
		if cert := s.certificate(); cert != nil {
			found = true
			out.Write(pem.EncodeToMemory(&pem.Block{Type: certificateType, Bytes: cert.Raw}))
			continue
		}
		valid = false
		out.WriteString(beginPrefix + s.label + "-----\n-----END " + s.label + "-----\n")
	}
	if valid && found {
		return out.Bytes(), true
	}
	if text {
		out.WriteString(InvalidDataPlaceholder + "\n")
	}
	return out.Bytes(), false
}

func NormalizePrivateKey(data []byte) ([]byte, bool) {
	var key *pem.Block
	for _, s := range scan(data) {
		parse, ok := privateKeyParsers[s.label]
		if !s.block || !ok {
			continue
		}
		if key != nil || !s.complete {
			return nil, false
		}
		der, err := decodeBody(s.body)
		if err != nil || parse(der) != nil {
			return nil, false
		}
		key = &pem.Block{Type: s.label, Bytes: der}
	}
	if key == nil {
		return nil, false
	}
	return pem.EncodeToMemory(key), true
}
