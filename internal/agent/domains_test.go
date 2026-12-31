package agent

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeWildcardCertificate(t *testing.T, notBefore, notAfter time.Time) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "*.example.test"},
		DNSNames:     []string{"*.example.test"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPath, keyPath := filepath.Join(t.TempDir(), "cert.pem"), filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func TestValidateSelfSignedWildcardDomainCertificate(t *testing.T) {
	now := time.Now()
	cert, key := writeWildcardCertificate(t, now.Add(-time.Hour), now.Add(time.Hour))
	cfg := Config{ProxyType: "nginx"}
	assignment, err := validateDomainAssignment(cfg, AssignDomainRequest{
		Domain: "example.test", TLSCert: cert, TLSKey: key,
	})
	if err != nil {
		t.Fatalf("valid self-signed wildcard certificate rejected: %v", err)
	}
	if assignment.Domain != "example.test" || assignment.TLSCert != cert || assignment.TLSKey != key {
		t.Fatalf("unexpected assignment: %+v", assignment)
	}
	if _, err := validateDomainAssignment(Config{ProxyType: "caddy"}, AssignDomainRequest{
		Domain: "example.test", TLSCert: cert, TLSKey: key,
	}); err == nil {
		t.Fatal("Caddy accepted manually assigned certificate paths")
	}
}

func TestValidateDomainCertificateRejectsExpiredAndMismatchedPair(t *testing.T) {
	now := time.Now()
	expiredCert, expiredKey := writeWildcardCertificate(t, now.Add(-48*time.Hour), now.Add(-24*time.Hour))
	cfg := Config{ProxyType: "apache"}
	if _, err := validateDomainAssignment(cfg, AssignDomainRequest{
		Domain: "example.test", TLSCert: expiredCert, TLSKey: expiredKey,
	}); err == nil {
		t.Fatal("expired wildcard certificate was accepted")
	}
	cert, key := writeWildcardCertificate(t, now.Add(-time.Hour), now.Add(time.Hour))
	_, otherKey := writeWildcardCertificate(t, now.Add(-time.Hour), now.Add(time.Hour))
	if _, err := validateDomainAssignment(cfg, AssignDomainRequest{
		Domain: "example.test", TLSCert: cert,
	}); err == nil {
		t.Fatal("certificate without private key was accepted")
	}
	if _, err := validateDomainAssignment(cfg, AssignDomainRequest{
		Domain: "example.test", TLSCert: cert, TLSKey: key,
	}); err != nil {
		t.Fatalf("valid certificate/key pair rejected: %v", err)
	}
	if _, err := validateDomainAssignment(cfg, AssignDomainRequest{
		Domain: "example.test", TLSCert: cert, TLSKey: otherKey,
	}); err == nil {
		t.Fatal("mismatched certificate/key pair was accepted")
	}
}
