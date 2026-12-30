package dashboard

import (
	"encoding/base64"
	"encoding/json"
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

	xmlNoCA := GenerateMobileConfigXMLWithCA([]string{"x"}, "192.168.1.50", nil)
	if strings.Contains(xmlNoCA, "com.apple.security.root") {
		t.Errorf("mobileconfig unexpectedly included com.apple.security.root when caCertDER is nil")
	}
}

func TestSetupOnboardingPageServed(t *testing.T) {
	store := config.NewStore(filepath.Join(t.TempDir(), "callsign.yaml"))
	h := NewHandler(store, net.ParseIP("192.168.1.50"))
	defer h.Close()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://192.168.1.50/setup", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /setup, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"Connect This Device", "Tailscale", "/setup/ios.mobileconfig", "/setup/callsign-companion.apk"} {
		if !strings.Contains(body, want) {
			t.Errorf("/setup page missing %q", want)
		}
	}
}

func TestRootCACertEndpoint(t *testing.T) {
	store := config.NewStore(filepath.Join(t.TempDir(), "callsign.yaml"))
	h := NewHandler(store, net.ParseIP("192.168.1.50"))
	defer h.Close()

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

func TestLANMutationsLockedByDefaultAndTokenAuth(t *testing.T) {
	store := config.NewStore(filepath.Join(t.TempDir(), "callsign.yaml"))
	h := NewHandler(store, net.ParseIP("192.168.1.50"))
	defer h.Close()

	body := `{"name":"plex","target":"32400"}`

	reqLAN := httptest.NewRequest(http.MethodPost, "http://x.local/api/services", strings.NewReader(body))
	reqLAN.Host = "x.local"
	reqLAN.RemoteAddr = "192.168.1.77:54321"
	recLAN := httptest.NewRecorder()
	h.ServeHTTP(recLAN, reqLAN)
	if recLAN.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for LAN mutation by default, got %d: %s", recLAN.Code, recLAN.Body.String())
	}

	reqLocal := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:43199/api/services", strings.NewReader(body))
	reqLocal.Host = "127.0.0.1:43199"
	reqLocal.RemoteAddr = "127.0.0.1:54322"
	recLocal := httptest.NewRecorder()
	h.ServeHTTP(recLocal, reqLocal)
	if recLocal.Code != http.StatusCreated {
		t.Fatalf("expected 201 for loopback mutation, got %d: %s", recLocal.Code, recLocal.Body.String())
	}

	store.SetSecurityFlags(false, "super-secret-token", false, "")

	reqBadTok := httptest.NewRequest(http.MethodDelete, "http://x.local/api/services/plex", nil)
	reqBadTok.Host = "x.local"
	reqBadTok.RemoteAddr = "192.168.1.77:54323"
	reqBadTok.Header.Set("X-Callsign-Token", "wrong")
	recBadTok := httptest.NewRecorder()
	h.ServeHTTP(recBadTok, reqBadTok)
	if recBadTok.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for wrong admin token, got %d", recBadTok.Code)
	}

	reqGoodTok := httptest.NewRequest(http.MethodDelete, "http://x.local/api/services/plex", nil)
	reqGoodTok.Host = "x.local"
	reqGoodTok.RemoteAddr = "192.168.1.77:54324"
	reqGoodTok.Header.Set("Authorization", "Bearer super-secret-token")
	recGoodTok := httptest.NewRecorder()
	h.ServeHTTP(recGoodTok, reqGoodTok)
	if recGoodTok.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid admin token, got %d: %s", recGoodTok.Code, recGoodTok.Body.String())
	}
}

func TestIdentityIncludesPeerProofWhenSecretSet(t *testing.T) {
	store := config.NewStore(filepath.Join(t.TempDir(), "callsign.yaml"))
	store.SetSecurityFlags(false, "", false, "mesh-secret-123")
	h := NewHandler(store, net.ParseIP("192.168.1.50"))
	defer h.Close()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://192.168.1.50/api/identity", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode identity: %v", err)
	}
	proof, _ := payload["peerProof"].(string)
	if len(proof) != 64 {
		t.Fatalf("expected 64-char hex HMAC peerProof, got %q", proof)
	}
}
