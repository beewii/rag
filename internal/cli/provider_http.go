package cli

import (
	"crypto/tls"
	"errors"
	"net/http"
	"time"
)

const maxProviderResponseBody = 2 << 20

func newProviderHTTPClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		transport.TLSClientConfig = transport.TLSClientConfig.Clone()
		transport.TLSClientConfig.MinVersion = tls.VersionTLS12
	}
	return &http.Client{
		Transport: limitedResponseTransport{base: transport},
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("identity provider redirect refused")
		},
	}
}

type limitedResponseTransport struct {
	base http.RoundTripper
}

func (t limitedResponseTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	if response.Body != nil {
		response.Body = http.MaxBytesReader(nil, response.Body, maxProviderResponseBody)
	}
	return response, nil
}
