//go:build integration

package provisioning

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func writeContractFixtures(t *testing.T) string {
	t.Helper()
	readPEM := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		block, _ := pem.Decode(data)
		if block == nil {
			t.Fatal("invalid test PEM")
		}
		return block.Bytes
	}
	ca, err := x509.ParseCertificate(readPEM(os.Getenv("GO_SAAS_PROVISIONING_CLIENT_CA_FILE")))
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.ParsePKCS8PrivateKey(readPEM(os.Getenv("GO_SAAS_TEST_CA_KEY")))
	if err != nil {
		t.Fatal(err)
	}
	caKey, ok := key.(crypto.Signer)
	if !ok {
		t.Fatal("invalid test CA key")
	}
	primary, _ := url.Parse("spiffe://go-saas/contract-test")
	rate, _ := url.Parse("spiffe://go-saas/contract-rate")
	wrong, _ := url.Parse("spiffe://go-saas/rejected")
	// Keep all private material under the shell-owned directory so signal
	// cleanup still removes it when the test process cannot run its cleanups.
	dir, err := os.MkdirTemp(filepath.Dir(os.Getenv("GO_SAAS_TEST_CA_KEY")), "harness-pki-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	now := time.Now()
	rejected := map[string]any{}
	var ratePair map[string]string
	for i, variant := range []string{"untrusted", "expired", "zero-uri", "two-uri", "wrong-uri", "cn-only", "rate"} {
		leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		leaf := &x509.Certificate{SerialNumber: big.NewInt(int64(i + 10)), Subject: pkix.Name{CommonName: "Contract test client"}, URIs: []*url.URL{primary}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
		parent, signer := ca, caKey
		switch variant {
		case "untrusted":
			otherKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			otherCA := *ca
			otherCA.PublicKey = &otherKey.PublicKey
			otherCA.Subject = pkix.Name{CommonName: "Untrusted test CA"}
			otherCA.SubjectKeyId = nil
			parent, signer = &otherCA, otherKey
		case "expired":
			leaf.NotAfter = now.Add(-time.Minute)
		case "zero-uri":
			leaf.URIs = nil
		case "two-uri":
			leaf.URIs = []*url.URL{primary, wrong}
		case "wrong-uri":
			leaf.URIs = []*url.URL{wrong}
		case "cn-only":
			leaf.URIs = nil
			leaf.Subject.CommonName = primary.String()
		case "rate":
			leaf.URIs = []*url.URL{rate}
		}
		der, err := x509.CreateCertificate(rand.Reader, leaf, parent, &leafKey.PublicKey, signer)
		if err != nil {
			t.Fatal(err)
		}
		keyDER, err := x509.MarshalECPrivateKey(leafKey)
		if err != nil {
			t.Fatal(err)
		}
		certPath, keyPath := filepath.Join(dir, variant+".pem"), filepath.Join(dir, variant+".key")
		writePEM(t, certPath, "CERTIFICATE", der)
		writePEM(t, keyPath, "EC PRIVATE KEY", keyDER)
		pair := map[string]string{"cert": certPath, "key": keyPath}
		if variant == "rate" {
			ratePair = pair
		} else {
			rejected[variant] = pair
		}
	}
	limit, err := strconv.Atoi(os.Getenv("GO_SAAS_PROVISIONING_RATE_LIMIT_PER_URI"))
	if err != nil || limit < 1 || limit >= 10000 {
		t.Fatal("invalid fixture rate limit")
	}
	window, err := time.ParseDuration(os.Getenv("GO_SAAS_PROVISIONING_RATE_LIMIT_WINDOW"))
	if err != nil || window < time.Second || window > time.Minute {
		t.Fatal("invalid fixture rate window")
	}
	seconds := int((window + time.Second - 1) / time.Second)
	fixture := map[string]any{"reserved_hostname": "reserved.localhost", "rejected": rejected, "rate": map[string]any{"client": ratePair, "requests": limit + 1, "reset_seconds": seconds}}
	data, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "fixtures.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
