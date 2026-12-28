package push

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"net/http"
	"testing"
	"time"
)

func TestAPNsRootsAndClient(t *testing.T) {
	remaining := []byte(apnsRootsPEM)
	expected := map[string]bool{
		"e793c9b02fd8aa13e21c31228accb08119643b749c898964b1746d46c3d4cbd2": false,
		"d7a7a0fb5d7e2731d771e9484ebcdef71d5f0c3e0a2948782bc83ee0ea699ef4": false,
	}
	for len(bytes.TrimSpace(remaining)) > 0 {
		block, rest := pem.Decode(remaining)
		if block == nil {
			t.Fatal("malformed CA PEM")
		}
		remaining = rest
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		fingerprint := sha256.Sum256(certificate.Raw)
		name := hex.EncodeToString(fingerprint[:])
		if _, ok := expected[name]; !ok {
			t.Fatal("unexpected bundled root", name)
		}
		expected[name] = true
		if !certificate.IsCA || !bytes.Equal(certificate.RawIssuer, certificate.RawSubject) {
			t.Fatal("expected a self-signed CA root")
		}
	}
	for fingerprint, found := range expected {
		if !found {
			t.Fatal("missing CA", fingerprint)
		}
	}
	client, err := newAPNsClient()
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	transport := client.Transport.(*http.Transport)
	config := transport.TLSClientConfig
	if config.InsecureSkipVerify || config.MinVersion != tls.VersionTLS12 || !transport.ForceAttemptHTTP2 {
		t.Fatal("TLS validation or HTTP/2 was weakened")
	}
	system, err := x509.SystemCertPool()
	if err == nil && system != nil {
		for _, subject := range system.Subjects() {
			found := false
			for _, candidate := range config.RootCAs.Subjects() {
				if bytes.Equal(subject, candidate) {
					found = true
					break
				}
			}
			if !found {
				t.Fatal("system trust was replaced")
			}
		}
	}
	if _, err := apnsTLSConfig("not PEM"); err == nil {
		t.Fatal("invalid CA accepted")
	}
}

func TestAPNsAdditionalRootVerification(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	root := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Offline Test CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, root, root, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	root, err = x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), DNSNames: []string{"localhost"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Minute),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		KeyUsage:    x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, root, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	config, err := apnsTLSConfig(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rootDER})))
	if err != nil {
		t.Fatal(err)
	}
	options := x509.VerifyOptions{Roots: config.RootCAs, DNSName: "localhost"}
	if _, err := leaf.Verify(options); err != nil {
		t.Fatal("additional root not trusted", err)
	}
	options.DNSName = "wrong.example"
	if _, err := leaf.Verify(options); err == nil {
		t.Fatal("wrong hostname accepted")
	}
	options.DNSName = "localhost"
	options.CurrentTime = now.Add(2 * time.Minute)
	if _, err := leaf.Verify(options); err == nil {
		t.Fatal("expired leaf accepted")
	}
	options.CurrentTime = now
	options.Roots = x509.NewCertPool()
	if _, err := leaf.Verify(options); err == nil {
		t.Fatal("unknown CA accepted")
	}
}
