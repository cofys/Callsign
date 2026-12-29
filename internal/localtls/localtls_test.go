package localtls

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/cofys/callsign/internal/config"
)

func TestLoadOrCreateCAIdempotent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")

	ca1, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("LoadOrCreate(1): %v", err)
	}
	if !ca1.Certificate().IsCA {
		t.Fatalf("expected IsCA=true")
	}
	fp1 := ca1.FingerprintSHA256()
	if fp1 == "" {
		t.Fatalf("expected non-empty SHA-256 fingerprint")
	}

	ca2, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatalf("LoadOrCreate(2): %v", err)
	}
	if ca2.FingerprintSHA256() != fp1 {
		t.Fatalf("expected second LoadOrCreate to reload identical CA (%s != %s)", ca2.FingerprintSHA256(), fp1)
	}
}

func TestManagerDynamicLeafCertAndAuthorization(t *testing.T) {
	caDir := filepath.Join(t.TempDir(), "ca")
	ca, err := LoadOrCreate(caDir)
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}

	store := config.NewStore(filepath.Join(t.TempDir(), "callsign.yaml"))
	store.SetRuntimeFlags("x", 80, 53, false, false)
	plex, _ := config.ParseServicePair("plex=32400")
	apiJohn, _ := config.ParseServicePair("api.john=8000")
	store.Upsert(plex)
	store.Upsert(apiJohn)

	mgr := NewManager(ca, store, net.ParseIP("192.168.1.50"), net.ParseIP("100.64.0.10"))

	roots := x509.NewCertPool()
	roots.AddCert(ca.Certificate())

	authorized := []string{"plex.x", "api.john", "plex.local", "x.local", "192.168.1.50", "100.64.0.10"}
	for _, host := range authorized {
		cert, err := mgr.GetCertificate(&tls.ClientHelloInfo{ServerName: host})
		if err != nil {
			t.Fatalf("GetCertificate(%q) failed: %v", host, err)
		}
		if cert.Leaf == nil {
			t.Fatalf("GetCertificate(%q) returned nil Leaf", host)
		}
		// Must verify cleanly against our Root CA
		if _, err := cert.Leaf.Verify(x509.VerifyOptions{
			DNSName:     host,
			Roots:       roots,
			CurrentTime: time.Now(),
			KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}); err != nil {
			t.Errorf("leaf cert for %q failed x509.Verify: %v", host, err)
		}
		// Apple iOS/macOS leaf validity rule: must be <= 398 days
		if cert.Leaf.NotAfter.Sub(cert.Leaf.NotBefore) > 398*24*time.Hour {
			t.Errorf("leaf cert for %q exceeds 398-day Apple limit", host)
		}
	}

	// Cache hit should return the exact same certificate pointer
	c1, _ := mgr.GetCertificate(&tls.ClientHelloInfo{ServerName: "api.john"})
	c2, _ := mgr.GetCertificate(&tls.ClientHelloInfo{ServerName: "api.john"})
	if c1 != c2 {
		t.Errorf("expected cached *tls.Certificate pointer to be reused")
	}

	// Unauthorized external hosts must be refused
	unauthorized := []string{"google.com", "github.com", "evil.example"}
	for _, host := range unauthorized {
		if _, err := mgr.GetCertificate(&tls.ClientHelloInfo{ServerName: host}); err == nil {
			t.Errorf("GetCertificate(%q) unexpectedly succeeded; want refusal", host)
		}
	}
}
