package nettls

import (
	"errors"
	"testing"
)

func TestPlatformVerifyFailed(t *testing.T) {
	if !platformVerifyFailed(errors.New(`Post "https://x": tls: failed to verify certificate: x509: OSStatus -26276`)) {
		t.Error("OSStatus error not detected")
	}
	if platformVerifyFailed(errors.New("x509: certificate signed by unknown authority")) {
		t.Error("a genuinely untrusted certificate must not trigger the fallback")
	}
}

func TestRootPoolFromEnv(t *testing.T) {
	t.Setenv("SSL_CERT_FILE", "/nonexistent")
	if _, err := rootPool(); err != nil {
		t.Skip("no system PEM bundle on this machine")
	}
}
