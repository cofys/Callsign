package mcp

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cofys/callsign/internal/config"
)

func TestResourcesReadTopology(t *testing.T) {
	store := config.NewStore(filepath.Join(t.TempDir(), "callsign.yaml"))
	store.SetRuntimeFlags("x", 8080, 5354, true, true)
	svc, err := config.NewService("ollama", "11434")
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	store.Upsert(svc)

	srv := NewServer(store, net.ParseIP("192.168.1.159"), net.ParseIP("100.85.12.34"), false, "")

	req := httptest.NewRequest(
		http.MethodPost,
		"http://x.local/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"callsign://topology"}}`),
	)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Result struct {
			Contents []struct {
				URI      string `json:"uri"`
				MimeType string `json:"mimeType"`
				Text     string `json:"text"`
			} `json:"contents"`
		} `json:"result"`
		Error *RPCError `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Error != nil {
		t.Fatalf("unexpected RPC error: %+v", resp.Error)
	}
	if len(resp.Result.Contents) != 1 || resp.Result.Contents[0].URI != "callsign://topology" {
		t.Fatalf("unexpected contents: %+v", resp.Result.Contents)
	}
	if !strings.Contains(resp.Result.Contents[0].Text, `"ollama"`) ||
		!strings.Contains(resp.Result.Contents[0].Text, `"100.85.12.34"`) {
		t.Fatalf("expected topology JSON to include service and tailscale IP, got: %s", resp.Result.Contents[0].Text)
	}

	// Unknown URI returns JSON-RPC invalid params error
	reqUnknown := httptest.NewRequest(
		http.MethodPost,
		"http://x.local/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"callsign://unknown"}}`),
	)
	recUnknown := httptest.NewRecorder()
	srv.ServeHTTP(recUnknown, reqUnknown)
	if !strings.Contains(recUnknown.Body.String(), `"code":-32602`) {
		t.Fatalf("expected -32602 for unknown resource URI, got: %s", recUnknown.Body.String())
	}
}

func TestHTTPNotificationReturnsAccepted(t *testing.T) {
	store := config.NewStore(filepath.Join(t.TempDir(), "callsign.yaml"))
	srv := NewServer(store, net.ParseIP("192.168.1.159"), nil, false, "")

	req := httptest.NewRequest(
		http.MethodPost,
		"http://x.local/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`),
	)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted for JSON-RPC notification, got %d: %s", rec.Code, rec.Body.String())
	}
}
