// Package nettls provides the HTTP transport mcp2cli uses for all requests.
//
// On macOS, Go verifies certificates through the system trust service
// (trustd). Sandboxes that block it make every HTTPS request fail with
// "x509: OSStatus -26276". When that happens the transport switches, for the
// rest of the process, to verifying in-process against a PEM root bundle:
// $SSL_CERT_FILE if set, else the system bundle at /etc/ssl/cert.pem.
package nettls

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
)

var bundles = []string{"/etc/ssl/cert.pem", "/etc/ssl/certs/ca-certificates.crt"}

type fallbackTransport struct {
	primary  http.RoundTripper
	once     sync.Once
	fallback http.RoundTripper
	ferr     error
	useFall  atomic.Bool
}

var shared = &fallbackTransport{primary: http.DefaultTransport}

// Transport returns the shared transport.
func Transport() http.RoundTripper { return shared }

// Client returns an HTTP client using the shared transport.
func Client() *http.Client { return &http.Client{Transport: shared} }

func (t *fallbackTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.useFall.Load() {
		return t.fallbackRT(r)
	}
	resp, err := t.primary.RoundTrip(r)
	if err == nil || !platformVerifyFailed(err) {
		return resp, err
	}
	// The handshake failed before any request body was sent, but the body
	// reader may still have been touched; only retry when it can be rebuilt.
	if r.Body != nil && r.Body != http.NoBody && r.GetBody == nil {
		return nil, err
	}
	fr, ferr := t.load()
	if ferr != nil {
		return nil, errors.Join(err, ferr)
	}
	t.useFall.Store(true)
	retry := r.Clone(r.Context())
	if r.GetBody != nil {
		if retry.Body, ferr = r.GetBody(); ferr != nil {
			return nil, ferr
		}
	}
	return fr.RoundTrip(retry)
}

func (t *fallbackTransport) fallbackRT(r *http.Request) (*http.Response, error) {
	fr, err := t.load()
	if err != nil {
		return nil, err
	}
	return fr.RoundTrip(r)
}

func (t *fallbackTransport) load() (http.RoundTripper, error) {
	t.once.Do(func() {
		pool, err := rootPool()
		if err != nil {
			t.ferr = err
			return
		}
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		t.fallback = tr
	})
	return t.fallback, t.ferr
}

func rootPool() (*x509.CertPool, error) {
	paths := bundles
	if f := os.Getenv("SSL_CERT_FILE"); f != "" {
		paths = append([]string{f}, paths...)
	}
	for _, p := range paths {
		pem, err := os.ReadFile(p) //nolint:gosec // G304: fixed bundle paths or $SSL_CERT_FILE
		if err != nil {
			continue
		}
		pool := x509.NewCertPool()
		if pool.AppendCertsFromPEM(pem) {
			return pool, nil
		}
	}
	return nil, errors.New("platform certificate verification is unavailable and no PEM root bundle was found (set SSL_CERT_FILE)")
}

// platformVerifyFailed reports whether err is the macOS trust service being
// unreachable, as opposed to a certificate that is actually invalid.
func platformVerifyFailed(err error) bool {
	return strings.Contains(err.Error(), "OSStatus")
}
