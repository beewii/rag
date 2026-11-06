//go:build integration

package provisioning

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestManagedContractIdentities(t *testing.T) {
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
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{pair}}}}
	defer client.CloseIdleConnections()
	request := func(method, path, body, condition string, status int) ([]byte, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if condition != "" {
			req.Header.Set("If-Match", condition)
		}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal("identity fixture transport failed")
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != status {
			t.Fatalf("%s status=%d want=%d err=%v body=%s", method, response.StatusCode, status, err, data)
		}
		if !validRequestID(response.Header.Get("X-Request-ID")) || (method == "GET" && response.Header.Get("Cache-Control") != "no-store") {
			t.Fatal("missing request protections")
		}
		return data, response.Header.Get("ETag")
	}
	const tenant = "/tenants/71000000-0000-0000-0000-000000000001"
	const member = tenant + "/members/72000000-0000-0000-0000-000000000001"
	const plain = `{"email":"identity-contact@example.test","tenant_role":"owner","status":"active"}`
	const identified = `{"email":"identity-contact@example.test","tenant_role":"owner","status":"active","identity":{"issuer":"https://issuer.example/Realm/","subject":"Subject-Exact"}}`
	request("PUT", tenant, `{"slug":"identity-contract","name":"Identity","status":"active"}`, "", 200)
	_, before := request("PUT", member, plain, "", 200)
	body, version := request("PUT", member, identified, before, 200)
	if version == before {
		t.Fatal("identity-only change did not update ETag")
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(identified), &want); err != nil {
		t.Fatal(err)
	}
	assertBody := func(data []byte) {
		t.Helper()
		var got map[string]any
		if err := json.Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatal("identity representation mismatch")
		}
	}
	assertBody(body)
	get, tag := request("GET", member, "", "", 200)
	assertBody(get)
	if tag != version {
		t.Fatal("GET version differs from PUT")
	}
	list, _ := request("GET", tenant+"/members?limit=1", "", "", 200)
	var page struct {
		Items []struct {
			Representation json.RawMessage `json:"representation"`
			ETag           string          `json:"etag"`
		} `json:"items"`
	}
	if err := json.Unmarshal(list, &page); err != nil || len(page.Items) != 1 || page.Items[0].ETag != version {
		t.Fatal("list identity/version mismatch")
	}
	assertBody(page.Items[0].Representation)
	_, retry := request("PUT", member, identified, version, 200)
	if retry != version {
		t.Fatal("identity retry changed ETag")
	}
	request("PUT", member, plain, before, 412)
	conflict, _ := request("PUT", member, strings.Replace(identified, "Subject-Exact", "Other-Person", 1), version, 409)
	if !strings.Contains(string(conflict), `"code":"identity_conflict"`) {
		t.Fatal("wrong account identity conflict code")
	}
	conflict, _ = request("PUT", tenant+"/members/72000000-0000-0000-0000-000000000002", strings.Replace(identified, "identity-contact@example.test", "other-contact@example.test", 1), "", 409)
	if !strings.Contains(string(conflict), `"code":"principal_conflict"`) {
		t.Fatal("wrong duplicate principal conflict code")
	}
	for _, invalid := range []string{`null`, `{}`, `{"issuer":"http://issuer.example","subject":"sub"}`, `{"issuer":"https://issuer.example","subject":""}`} {
		request("PUT", member, strings.TrimSuffix(plain, "}")+`,"identity":`+invalid+`}`, "", 400)
	}
	get, tag = request("GET", member, "", "", 200)
	assertBody(get)
	if tag != version {
		t.Fatal("rejected request changed version")
	}
	removed, tag := request("PUT", member, plain, version, 200)
	if tag == version || strings.Contains(string(removed), `"identity"`) {
		t.Fatal("identity declaration not removed")
	}
}
