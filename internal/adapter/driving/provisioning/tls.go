package provisioning

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
)

func LoadTLSConfig(certFile, keyFile, clientCAFile string, allowedClientURIs []string) (*tls.Config, error) {
	certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load provisioning server certificate: %w", err)
	}
	caData, err := os.ReadFile(clientCAFile)
	if err != nil {
		return nil, fmt.Errorf("read provisioning client CA: %w", err)
	}
	clientCAs := x509.NewCertPool()
	if !clientCAs.AppendCertsFromPEM(caData) {
		return nil, fmt.Errorf("provisioning client CA contains no certificates")
	}
	allowed := allowedURISet(allowedClientURIs)
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{certificate},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    clientCAs,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 || len(state.PeerCertificates[0].URIs) != 1 {
				return errors.New("provisioning client certificate must contain exactly one URI SAN")
			}
			if _, ok := allowed[state.PeerCertificates[0].URIs[0].String()]; !ok {
				return errors.New("provisioning client certificate URI SAN is not authorized")
			}
			return nil
		},
	}, nil
}
