package provisioning

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadTLSConfigRequiresTLS13VerifiedClientsAndAuthorizedURI(t *testing.T) {
	certFile, keyFile, caFile := writeServerPKI(t)
	config, err := LoadTLSConfig(certFile, keyFile, caFile, []string{allowedURI})
	if err != nil {
		t.Fatal(err)
	}
	if config.MinVersion != tls.VersionTLS13 || config.ClientAuth != tls.RequireAndVerifyClientCert || config.ClientCAs == nil {
		t.Fatalf("TLS config=%+v", config)
	}
	allowed, _ := url.Parse(allowedURI)
	other, _ := url.Parse("spiffe://other/workload")
	tests := []struct {
		name         string
		certificates []*x509.Certificate
		wantError    bool
	}{{name: "missing", wantError: true}, {name: "allowed", certificates: []*x509.Certificate{{URIs: []*url.URL{allowed}}}}, {name: "unauthorized", certificates: []*x509.Certificate{{URIs: []*url.URL{other}}}, wantError: true}, {name: "multiple", certificates: []*x509.Certificate{{URIs: []*url.URL{allowed, other}}}, wantError: true}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := config.VerifyConnection(tls.ConnectionState{PeerCertificates: tt.certificates})
			if (err != nil) != tt.wantError {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestLoadTLSConfigRejectsUnreadableOrInvalidMaterial(t *testing.T) {
	if _, err := LoadTLSConfig("missing", "missing", "missing", []string{allowedURI}); err == nil {
		t.Fatal("missing files accepted")
	}
	directory := t.TempDir()
	cert, key, ca := writeServerPKI(t)
	invalidCA := filepath.Join(directory, "ca.pem")
	if err := os.WriteFile(invalidCA, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTLSConfig(cert, key, invalidCA, []string{allowedURI}); err == nil {
		t.Fatal("invalid CA accepted")
	}
	_ = ca
}

func writeServerPKI(t *testing.T) (string, string, string) {
	t.Helper()
	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverTemplate := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTemplate, ca, &serverKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	certFile := filepath.Join(directory, "server.pem")
	keyFile := filepath.Join(directory, "server-key.pem")
	caFile := filepath.Join(directory, "ca.pem")
	writePEM(t, certFile, "CERTIFICATE", serverDER)
	writePEM(t, keyFile, "EC PRIVATE KEY", keyDER)
	writePEM(t, caFile, "CERTIFICATE", caDER)
	return certFile, keyFile, caFile
}

func writePEM(t *testing.T, path, kind string, data []byte) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := pem.Encode(file, &pem.Block{Type: kind, Bytes: data}); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}
