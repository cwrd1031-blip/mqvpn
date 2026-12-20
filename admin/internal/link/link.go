// Package link builds mqvpn:// connection links the same way as
// `mqvpn --show-link` (src/show_link.c, src/mqvpn_link.c).
package link

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// CertPin reads a PEM certificate and returns its pin (base64url SHA-256 of
// the SubjectPublicKeyInfo, no padding) and whether it is self-signed. A
// CA-issued certificate gets no pin in the link.
func CertPin(path string) (pin string, selfSigned bool, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return "", false, errors.New("no PEM certificate in " + path)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return "", false, err
	}
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	pin = base64.RawURLEncoding.EncodeToString(sum[:])
	selfSigned = cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) == nil
	return pin, selfSigned, nil
}

func escape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// Format returns mqvpn://host:port?key=KEY[&pin=PIN].
func Format(host string, port int, key, pin string) (string, error) {
	if host == "" || strings.HasPrefix(host, "[") || key == "" || len(key) > 255 || port < 1 || port > 65535 {
		return "", errors.New("cannot build a link: bad host, port or key")
	}
	for i := 0; i < len(key); i++ {
		if key[i] < 0x20 || key[i] == 0x7f {
			return "", errors.New("cannot build a link: control byte in key")
		}
	}
	h := host
	if strings.Contains(host, ":") {
		h = "[" + host + "]"
	}
	s := "mqvpn://" + h + ":" + strconv.Itoa(port) + "?key=" + escape(key)
	if pin != "" {
		s += "&pin=" + escape(pin)
	}
	return s, nil
}
