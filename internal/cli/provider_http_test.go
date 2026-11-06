package cli

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestProviderHTTPClientIsBoundedAndDoesNotFollowRedirects(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/target", http.StatusFound)
	})
	mux.HandleFunc("GET /large", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.CopyN(w, zeroReader{}, maxProviderResponseBody+1)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	client := newProviderHTTPClient(time.Second)
	if client.Timeout != time.Second {
		t.Fatalf("provider client timeout = %v", client.Timeout)
	}
	if _, err := client.Get(server.URL + "/redirect"); err == nil {
		t.Fatal("redirect was followed")
	}
	response, err := client.Get(server.URL + "/large")
	if err != nil {
		t.Fatalf("GET large response: %v", err)
	}
	defer response.Body.Close()
	if _, err := io.ReadAll(response.Body); err == nil {
		t.Fatal("oversized provider response was not rejected")
	}

	limited := client.Transport.(limitedResponseTransport)
	transport := limited.base.(*http.Transport)
	if transport.TLSClientConfig == nil || transport.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Fatal("provider client does not enforce TLS 1.2 or newer")
	}
}

type zeroReader struct{}

func (zeroReader) Read(buffer []byte) (int, error) {
	for i := range buffer {
		buffer[i] = 0
	}
	return len(buffer), nil
}
