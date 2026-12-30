package config

import (
	"path/filepath"
	"testing"
)

func TestMultiExtensionServicesAndResolution(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "callsign.yaml")
	store := NewStore(cfgPath)
	store.SetRuntimeFlags("x", 80, 53, false, false)

	// Bare service attaches to primary domain (.x)
	plex, err := ParseServicePair("plex=32400")
	if err != nil {
		t.Fatalf("ParseServicePair(plex): %v", err)
	}
	if plex.Domain != "" || plex.FQDN("x") != "plex.x" || plex.LocalFQDN() != "plex.local" {
		t.Fatalf("unexpected bare service: %+v", plex)
	}
	store.Upsert(plex)

	// Dotted service invents a new custom extension (.john) automatically
	apiJohn, err := ParseServicePair("api.john=8000")
	if err != nil {
		t.Fatalf("ParseServicePair(api.john): %v", err)
	}
	if apiJohn.Domain != "john" || apiJohn.Label() != "api" || apiJohn.FQDN("x") != "api.john" {
		t.Fatalf("unexpected dotted service: %+v", apiJohn)
	}
	store.Upsert(apiJohn)

	// Second extension with the same label ("api.lab") does not collide
	apiLab, err := ParseServicePair("api.lab=9000")
	if err != nil {
		t.Fatalf("ParseServicePair(api.lab): %v", err)
	}
	store.Upsert(apiLab)

	// Domains list includes primary + auto-registered extensions
	domains := store.Domains()
	wantDomains := map[string]bool{"x": true, "john": true, "lab": true}
	if len(domains) != len(wantDomains) {
		t.Fatalf("Domains() = %v, want 3 domains", domains)
	}
	for _, d := range domains {
		if !wantDomains[d] {
			t.Errorf("unexpected domain %q in %v", d, domains)
		}
	}

	// Host resolution routes each FQDN to its exact upstream
	if got, ok := store.ResolveHost("plex.x"); !ok || got.HostPort != "127.0.0.1:32400" {
		t.Fatalf("ResolveHost(plex.x) = %+v, %v", got, ok)
	}
	if got, ok := store.ResolveHost("api.john"); !ok || got.HostPort != "127.0.0.1:8000" {
		t.Fatalf("ResolveHost(api.john) = %+v, %v", got, ok)
	}
	if got, ok := store.ResolveHost("api.lab"); !ok || got.HostPort != "127.0.0.1:9000" {
		t.Fatalf("ResolveHost(api.lab) = %+v, %v", got, ok)
	}
	if got, ok := store.ResolveHost("plex.local"); !ok || got.HostPort != "127.0.0.1:32400" {
		t.Fatalf("ResolveHost(plex.local) = %+v, %v", got, ok)
	}
	if _, ok := store.ResolveHost("plex.john"); ok {
		t.Fatalf("plex.john should not resolve when plex is only on primary domain .x")
	}

	// Save & reload round-trip preserves all custom extensions
	if err := store.Save(); err != nil {
		t.Fatalf("Save(): %v", err)
	}
	reloaded := NewStore(cfgPath)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if got, ok := reloaded.ResolveHost("api.john"); !ok || got.HostPort != "127.0.0.1:8000" {
		t.Fatalf("reloaded ResolveHost(api.john) = %+v, %v", got, ok)
	}
	if len(reloaded.Domains()) != 3 {
		t.Fatalf("reloaded Domains() = %v, want 3", reloaded.Domains())
	}
}

func TestBlocksAdminSocketSSRFTarget(t *testing.T) {
	blocked := []string{
		"admin=43199",
		"admin=:43199",
		"admin=127.0.0.1:43199",
		"admin=http://localhost:43199",
		"admin=http://[::1]:43199",
	}
	for _, expr := range blocked {
		if _, err := ParseServicePair(expr); err == nil {
			t.Errorf("ParseServicePair(%q) unexpectedly succeeded; must block admin port 43199", expr)
		}
	}

	// Non-loopback host on 43199 is fine
	if _, err := ParseServicePair("remote=192.168.1.99:43199"); err != nil {
		t.Errorf("ParseServicePair(remote=192.168.1.99:43199) failed: %v", err)
	}
}
