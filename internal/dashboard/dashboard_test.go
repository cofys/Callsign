package dashboard

import (
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cofys/callsign/internal/config"
)

func TestGenerateMobileConfigXMLWithCA(t *testing.T) {
	fakeDER := []byte("callsign-test-root-ca-der-bytes")
	xml := GenerateMobileConfigXMLWithCA([]string{"x", "john"}, "192.168.1.50", fakeDER)

	checks := []string{
		"<string>com.apple.dnsSettings.managed</string>",
		"<string>com.apple.security.root</string>",
		"<string>callsign-local-ca.cer</string>",
		"<string>x</string>",
		"<string>john</string>",
		"<string>local</string>",
		"<data>" + base64.StdEncoding.EncodeToString(fakeDER) + "</data>",
	}
	for _, want := range checks {
		if !strings.Contains(xml, want) {
			t.Errorf("mobileconfig missing %q", want)
		}
	}

	// Without CA bytes, no root cert payload should be emitted
	xmlNoCA := GenerateMobileConfigXMLWithCA([]string{"x"}, "192.168.1.50", nil)
	if strings.Contains(xmlNoCA, "com.apple.security.root") {
		t.Errorf("mobileconfig unexpectedly included com.apple.security.root when caCertDER is nil")
	}
}

func TestRootCACertEndpoint(t *testing.T) {
	store := config.NewStore(filepath.Join(t.TempDir(), "callsign.yaml"))
	h := NewHandler(store, net.ParseIP("192.168.1.50"))
	defer h.Close()

	// Before CA is attached, /setup/ca.crt returns 404
	rec404 := httptest.NewRecorder()
	h.ServeHTTP(rec404, httptest.NewRequest(http.MethodGet, "http://x.local/setup/ca.crt", nil))
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 before SetCA, got %d", rec404.Code)
	}

	pemData := []byte("-----BEGIN CERTIFICATE-----\nTEST\n-----END CERTIFICATE-----\n")
	h.SetCA([]byte("der"), pemData, true)

	rec200 := httptest.NewRecorder()
	h.ServeHTTP(rec200, httptest.NewRequest(http.MethodGet, "http://x.local/setup/ca.crt", nil))
	if rec200.Code != http.StatusOK {
		t.Fatalf("expected 200 after SetCA, got %d", rec200.Code)
	}
	if rec200.Body.String() != string(pemData) {
		t.Fatalf("unexpected CA PEM body: %q", rec200.Body.String())
	}
}
