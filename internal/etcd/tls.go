package etcd

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"strings"
)

// loadTLS reads the TLS material named by the paths. Every nonblank CA
// path must contribute at least one PEM certificate, so one valid CA never
// masks another bad one. A named client certificate or key must be
// readable and non-empty. When exactly one of the pair is named, loadTLS
// logs one warning and configures no client certificate; that lone file
// does not count as TLS material, so it never flips the default scheme to
// https. configured reports whether any TLS material was loaded.
func loadTLS(caPaths, certPath, keyPath string) (cfg *tls.Config, configured bool, err error) {
	var pool *x509.CertPool
	for _, path := range strings.Split(caPaths, ",") {
		if path = strings.TrimSpace(path); path == "" {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, false, fmt.Errorf("reading CA certificate %q: %w", path, err)
		}
		if !x509.NewCertPool().AppendCertsFromPEM(b) {
			return nil, false, fmt.Errorf("CA certificate %q holds no PEM certificates", path)
		}
		if pool == nil {
			pool = x509.NewCertPool()
		}
		pool.AppendCertsFromPEM(b)
	}
	certPEM, err := readNamedFile("client certificate", certPath)
	if err != nil {
		return nil, false, err
	}
	keyPEM, err := readNamedFile("client key", keyPath)
	if err != nil {
		return nil, false, err
	}

	var certs []tls.Certificate
	switch {
	case certPEM != nil && keyPEM != nil:
		pair, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return nil, false, fmt.Errorf("loading client certificate %q and key %q: %w", certPath, keyPath, err)
		}
		certs = []tls.Certificate{pair}
	case certPEM != nil || keyPEM != nil:
		warningLogger.Printf("warning: client certificate %q and key %q must both be set; ignoring the incomplete pair", certPath, keyPath)
	}

	if pool == nil && certs == nil {
		return nil, false, nil
	}
	return &tls.Config{RootCAs: pool, Certificates: certs}, true, nil
}

// readNamedFile reads path, returning nil when path is empty and an error
// naming the path when it cannot be read or is empty.
func readNamedFile(what, path string) ([]byte, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s %q: %w", what, path, err)
	}
	if len(b) == 0 {
		return nil, fmt.Errorf("%s %q is empty", what, path)
	}
	return b, nil
}
