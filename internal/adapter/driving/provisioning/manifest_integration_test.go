//go:build integration

package provisioning

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"
)

func TestManagedContractFullManifest(t *testing.T) {
	base := os.Getenv("GO_SAAS_TEST_PROVISIONING_URL")
	if base == "" {
		t.Skip("run make test-contract for the managed fixture")
	}
	pair, err := tls.LoadX509KeyPair(os.Getenv("GO_SAAS_TEST_CLIENT_CERT"), os.Getenv("GO_SAAS_TEST_CLIENT_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	ca, err := os.ReadFile(os.Getenv("GO_SAAS_PROVISIONING_CLIENT_CA_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("invalid CA")
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{pair}}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), "GET", base+"/manifest?profile="+ManifestProfile, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var manifest fullManifest
	if err := json.NewDecoder(res.Body).Decode(&manifest); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" || !validRequestID(res.Header.Get("X-Request-ID")) || res.Header.Get("Link") == "" {
		t.Fatalf("manifest headers: %d %v", res.StatusCode, res.Header)
	}
	if manifest.Version != "contract-fixture" || manifest.ContractVersion != "0.1.0-draft.3" || manifest.Profile != ManifestProfile || len(manifest.Resources) != 8 || len(manifest.Authorization) != 2 || manifest.Commit == "" {
		t.Fatalf("manifest=%+v", manifest)
	}
	if !slices.Contains(manifest.EventTypes, "member.tenant_role_changed.v1") || !slices.Contains(manifest.EventTypes, "team_membership.granted.v1") {
		t.Fatal("missing console fact vocabulary")
	}
	for _, resource := range manifest.Resources {
		if resource.Type == "fixture" {
			t.Fatal("test resource included in production binary")
		}
	}
}
