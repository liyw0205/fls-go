package app

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"time"
)

// tlsConfig loads and validates the HTTPS material from the serve flags.
// It returns nil when TLS is not configured, keeping the plain HTTP default.
// The certificate/key pair must match, the leaf must be inside its validity
// window, and the private key must stay owner-readable only. X-Forwarded-*
// headers remain untrusted unless --trusted-proxies explicitly allows the
// direct reverse proxy peer's X-Forwarded-Proto for origin and cookie checks.
func (c Config) tlsConfig() (*tls.Config, error) {
	if c.TLSCert == "" {
		return nil, nil
	}
	if err := checkPrivateKeyFile(c.TLSKey); err != nil {
		return nil, err
	}
	pair, err := tls.LoadX509KeyPair(c.TLSCert, c.TLSKey)
	if err != nil {
		return nil, fmt.Errorf("tls-cert and tls-key are not a usable pair: %w", err)
	}
	if len(pair.Certificate) == 0 {
		return nil, errors.New("tls-cert contains no certificate")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("tls-cert leaf is unparsable: %w", err)
	}
	now := time.Now()
	switch {
	case now.Before(leaf.NotBefore):
		return nil, fmt.Errorf("certificate for %s is not valid before %s", leaf.Subject, leaf.NotBefore.Format(time.RFC3339))
	case now.After(leaf.NotAfter):
		return nil, fmt.Errorf("certificate for %s expired at %s", leaf.Subject, leaf.NotAfter.Format(time.RFC3339))
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pair},
		NextProtos:   []string{"h2", "http/1.1"},
	}, nil
}
