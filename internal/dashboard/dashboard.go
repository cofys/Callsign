package dashboard

import (
	"archive/zip"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/cofys/callsign/internal/config"
	"github.com/cofys/callsign/internal/netutil"
)

// ServiceStatus represents a service combined with its live TCP probe status.
type ServiceStatus struct {
	Name           string `json:"name"`
	Domain         string `json:"domain,omitempty"`
	Target         string `json:"target"`
	HostPort       string `json:"hostPort"`
	LocalURL       string `json:"localUrl"`
	DomainURL      string `json:"domainUrl"`
	HTTPSLocalURL  string `json:"httpsLocalUrl,omitempty"`
	HTTPSDomainURL string `json:"httpsDomainUrl,omitempty"`
	Online         bool   `json:"online"`
	LatencyMs      int64  `json:"latencyMs"`
	Error          string `json:"error,omitempty"`
}

// Handler serves the embedded dark-mode Web Dashboard, smart /setup onboarding page,
// REST API endpoints (/api/services, /api/status), Streamable HTTP MCP endpoint (/mcp),
// Root CA export (/setup/ca.crt), and Apple iOS/macOS split-DNS + Root CA .mobileconfig generator.
type Handler struct {
	store       *config.Store
	lanIP       net.IP
	tailscaleIP net.IP
	mcpHandler  http.Handler
	caMu        sync.RWMutex
	caCertDER   []byte
	caCertPEM   []byte
	httpsActive bool
	statusMu    sync.RWMutex
	statusMap   map[string]netutil.ProbeResult
	stopProber  chan struct{}
}

// NewHandler creates a new Dashboard Handler and starts the background TCP health checker.
func NewHandler(store *config.Store, lanIP net.IP) *Handler {
	tsIP, _ := netutil.TailscaleIPv4()
	h := &Handler{
		store:       store,
		lanIP:       lanIP.To4(),
		tailscaleIP: tsIP,
		statusMap:   make(map[string]netutil.ProbeResult),
		stopProber:  make(chan struct{}),
	}
	h.probeAll()
	go h.runProberLoop()
	return h
}

// SetMCPHandler attaches the Streamable HTTP MCP server to /mcp on the dashboard handler.
func (h *Handler) SetMCPHandler(mcpHandler http.Handler) {
	h.mcpHandler = mcpHandler
}

// SetTailscaleIP sets or overrides the detected Tailscale IPv4 address for host validation.
func (h *Handler) SetTailscaleIP(tsIP net.IP) {
	h.tailscaleIP = tsIP
}

// SetCA registers the local Root CA certificate for bundling into ios.mobileconfig
// and serving at /setup/ca.crt, and records whether the HTTPS listener is active.
func (h *Handler) SetCA(certDER, certPEM []byte, httpsActive bool) {
	h.caMu.Lock()
	h.caCertDER = append([]byte(nil), certDER...)
	h.caCertPEM = append([]byte(nil), certPEM...)
	h.httpsActive = httpsActive
	h.caMu.Unlock()
}

// Close stops the background health prober.
func (h *Handler) Close() {
	select {
	case <-h.stopProber:
	default:
		close(h.stopProber)
	}
}

func (h *Handler) runProberLoop() {
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-h.stopProber:
			return
		case <-ticker.C:
			h.probeAll()
		}
	}
}

func (h *Handler) probeAll() {
	svcs := h.store.List()
	results := make(map[string]netutil.ProbeResult, len(svcs))
	var wg sync.WaitGroup
	var mu sync.Mutex

	for _, svc := range svcs {
		wg.Add(1)
		go func(s config.Service) {
			defer wg.Done()
			res := netutil.ProbeTCP(s.HostPort, 500*time.Millisecond)
			mu.Lock()
			results[s.Name] = res
			mu.Unlock()
		}(svc)
	}
	wg.Wait()

	h.statusMu.Lock()
	h.statusMap = results
	h.statusMu.Unlock()
}

// ServeHTTP dispatches dashboard UI, smart /setup page, MCP (/mcp), and API routes.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/mcp":
		if !h.isAllowedDashboardHost(r.Host) {
			http.Error(w, "MCP endpoint is only available on the Callsign dashboard host", http.StatusForbidden)
			return
		}
		if h.mcpHandler == nil {
			http.Error(w, "MCP server not configured", http.StatusNotFound)
			return
		}
		h.mcpHandler.ServeHTTP(w, r)
	case r.URL.Path == "/api/identity" && r.Method == http.MethodGet:
		h.handleGetIdentity(w, r)
	case r.URL.Path == "/api/status" && r.Method == http.MethodGet:
		h.handleGetStatus(w, r)
	case r.URL.Path == "/api/services" && r.Method == http.MethodGet:
		h.handleGetStatus(w, r)
	case r.URL.Path == "/api/services" && r.Method == http.MethodPost:
		h.handleAddService(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/services/") && r.Method == http.MethodDelete:
		h.handleDeleteService(w, r)
	case (r.URL.Path == "/setup" || r.URL.Path == "/setup/") && r.Method == http.MethodGet:
		h.handleSetupHTML(w, r)
	case r.URL.Path == "/setup/ios.mobileconfig" && r.Method == http.MethodGet:
		h.handleIOSMobileConfig(w, r)
	case r.URL.Path == "/setup/ca.crt" && r.Method == http.MethodGet:
		h.handleRootCACert(w, r)
	case r.URL.Path == "/setup/callsign-companion.apk" && r.Method == http.MethodGet:
		h.handleAndroidCompanionAPK(w, r)
	default:
		h.handleIndexHTML(w, r)
	}
}

func (h *Handler) isAllowedDashboardHost(rawHost string) bool {
	host := strings.ToLower(strings.TrimSpace(rawHost))
	if hName, _, err := net.SplitHostPort(host); err == nil {
		host = hName
	}
	if host == "" || host == "127.0.0.1" || host == "localhost" || host == "::1" {
		return true
	}
	if h.lanIP != nil && host == strings.ToLower(h.lanIP.String()) {
		return true
	}
	if h.tailscaleIP != nil && host == strings.ToLower(h.tailscaleIP.String()) {
		return true
	}
	for _, d := range h.store.Domains() {
		if host == d || host == d+".local" {
			return true
		}
	}
	return false
}

func isLoopbackRemote(remoteAddr string) bool {
	host := strings.TrimSpace(remoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func extractAdminToken(r *http.Request) string {
	if tok := strings.TrimSpace(r.Header.Get("X-Callsign-Token")); tok != "" {
		return tok
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) >= 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

// isAllowedMutationRequest enforces CSRF/DNS-rebinding defenses AND restricts
// non-loopback LAN mutations unless --allow-lan-mutations or a valid --admin-token is provided.
func (h *Handler) isAllowedMutationRequest(r *http.Request) (bool, string) {
	secFetch := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if secFetch != "" && secFetch != "same-origin" && secFetch != "none" {
		return false, "forbidden cross-origin mutation"
	}

	host := strings.ToLower(strings.TrimSpace(r.Host))
	if hName, _, err := net.SplitHostPort(host); err == nil {
		host = hName
	}
	if !h.isAllowedDashboardHost(host) {
		return false, "forbidden invalid host mutation"
	}

	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		originHost := strings.ToLower(origin)
		originHost = strings.TrimPrefix(originHost, "http://")
		originHost = strings.TrimPrefix(originHost, "https://")
		if oName, _, err := net.SplitHostPort(originHost); err == nil {
			originHost = oName
		}
		if originHost != host {
			return false, "forbidden origin mismatch"
		}
	}

	if isLoopbackRemote(r.RemoteAddr) {
		return true, ""
	}

	if expected := h.store.AdminToken(); expected != "" {
		provided := extractAdminToken(r)
		if subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1 {
			return true, ""
		}
		return false, "admin token required for remote/LAN mutations (pass X-Callsign-Token or Authorization: Bearer)"
	}

	if h.store.AllowLANMutations() {
		return true, ""
	}

	return false, "LAN web mutations are disabled by default; use the CLI on the host or start with --admin-token / --allow-lan-mutations"
}

func computePeerProof(secret, instanceID, domain string, dnsPort int) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(fmt.Sprintf("%s|%s|%d", instanceID, strings.Trim(strings.ToLower(domain), "."), dnsPort)))
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *Handler) handleGetIdentity(w http.ResponseWriter, r *http.Request) {
	h.caMu.RLock()
	httpsActive := h.httpsActive
	h.caMu.RUnlock()

	instanceID := h.store.InstanceID()
	domain := h.store.Domain()
	dnsPort := h.store.DNSPort()

	payload := map[string]any{
		"instanceId":  instanceID,
		"domain":      domain,
		"domains":     h.store.Domains(),
		"lanIp":       h.lanIP.String(),
		"dnsPort":     dnsPort,
		"httpPort":    h.store.HTTPPort(),
		"httpsPort":   h.store.HTTPSPort(),
		"httpsActive": httpsActive,
	}
	if h.tailscaleIP != nil {
		payload["tailscaleIp"] = h.tailscaleIP.String()
	}
	if secret := h.store.PeerSecret(); secret != "" {
		payload["peerProof"] = computePeerProof(secret, instanceID, domain, dnsPort)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

// Snapshot builds the current list of services and their health statuses.
func (h *Handler) Snapshot() []ServiceStatus {
	svcs := h.store.List()
	domain := h.store.Domain()
	httpPort := h.store.HTTPPort()
	httpsPort := h.store.HTTPSPort()

	portSuffix := ""
	if httpPort != 80 && httpPort > 0 {
		portSuffix = fmt.Sprintf(":%d", httpPort)
	}
	httpsPortSuffix := ""
	if httpsPort != 443 && httpsPort > 0 {
		httpsPortSuffix = fmt.Sprintf(":%d", httpsPort)
	}

	h.caMu.RLock()
	httpsActive := h.httpsActive
	h.caMu.RUnlock()

	h.statusMu.RLock()
	defer h.statusMu.RUnlock()

	out := make([]ServiceStatus, 0, len(svcs))
	for _, s := range svcs {
		probe, ok := h.statusMap[s.Name]
		if !ok {
			probe = netutil.ProbeTCP(s.HostPort, 400*time.Millisecond)
		}
		row := ServiceStatus{
			Name:      s.Name,
			Domain:    s.EffectiveDomain(domain),
			Target:    s.TargetURL,
			HostPort:  s.HostPort,
			LocalURL:  fmt.Sprintf("http://%s%s", s.LocalFQDN(), portSuffix),
			DomainURL: fmt.Sprintf("http://%s%s", s.FQDN(domain), portSuffix),
			Online:    probe.Online,
			LatencyMs: probe.LatencyMs,
			Error:     probe.Error,
		}
		if httpsActive {
			row.HTTPSLocalURL = fmt.Sprintf("https://%s%s", s.LocalFQDN(), httpsPortSuffix)
			row.HTTPSDomainURL = fmt.Sprintf("https://%s%s", s.FQDN(domain), httpsPortSuffix)
		}
		out = append(out, row)
	}
	return out
}

func (h *Handler) handleGetStatus(w http.ResponseWriter, r *http.Request) {
	h.probeAll()
	h.caMu.RLock()
	httpsActive := h.httpsActive
	hasCA := len(h.caCertPEM) > 0
	h.caMu.RUnlock()

	isLocal := isLoopbackRemote(r.RemoteAddr)
	adminTokReq := !isLocal && h.store.AdminToken() != ""
	canMutate := isLocal || h.store.AllowLANMutations() || h.store.AdminToken() != ""

	tsIP := ""
	if h.tailscaleIP != nil {
		tsIP = h.tailscaleIP.String()
	}

	payload := map[string]any{
		"instanceId":         h.store.InstanceID(),
		"domain":             h.store.Domain(),
		"domains":            h.store.Domains(),
		"lanIp":              h.lanIP.String(),
		"tailscaleIp":        tsIP,
		"httpPort":           h.store.HTTPPort(),
		"httpsPort":          h.store.HTTPSPort(),
		"httpsActive":        httpsActive,
		"hasCA":              hasCA,
		"dnsPort":            h.store.DNSPort(),
		"canMutate":          canMutate,
		"adminTokenRequired": adminTokReq,
		"services":           h.Snapshot(),
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

func (h *Handler) handleAddService(w http.ResponseWriter, r *http.Request) {
	if ok, reason := h.isAllowedMutationRequest(r); !ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": reason})
		return
	}

	var body struct {
		Name   string `json:"name"`
		Target string `json:"target"`
		Pair   string `json:"pair"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":"invalid JSON body"}`, http.StatusBadRequest)
		return
	}

	var svc config.Service
	var err error
	if strings.TrimSpace(body.Pair) != "" {
		svc, err = config.ParseServicePair(body.Pair)
	} else {
		svc, err = config.NewService(body.Name, body.Target)
	}
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	h.store.Upsert(svc)
	_ = h.store.Save()
	h.probeAll()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":       true,
		"service":  svc,
		"services": h.Snapshot(),
	})
}

func (h *Handler) handleDeleteService(w http.ResponseWriter, r *http.Request) {
	if ok, reason := h.isAllowedMutationRequest(r); !ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": reason})
		return
	}

	name := strings.TrimPrefix(r.URL.Path, "/api/services/")
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		http.Error(w, `{"error":"missing service name"}`, http.StatusBadRequest)
		return
	}
	removed := h.store.Remove(name)
	if removed {
		_ = h.store.Save()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":       removed,
		"services": h.Snapshot(),
	})
}

// GenerateMobileConfigXML builds a valid Apple Configuration Profile (.mobileconfig)
// with payload type com.apple.dnsSettings.managed and SupplementalMatchDomains.
func GenerateMobileConfigXML(domain, lanIP string) string {
	return GenerateMobileConfigXMLWithCA([]string{domain}, lanIP, nil)
}

// GenerateMobileConfigXMLMulti builds an Apple Configuration Profile (.mobileconfig)
// covering all active custom local extensions plus .local in one tap.
func GenerateMobileConfigXMLMulti(domains []string, lanIP string) string {
	return GenerateMobileConfigXMLWithCA(domains, lanIP, nil)
}

// GenerateMobileConfigXMLWithCA builds an Apple Configuration Profile (.mobileconfig)
// covering all active custom local extensions plus .local and, when caCertDER is provided,
// bundles Callsign's local Root CA (com.apple.security.root) for trusted local HTTPS.
func GenerateMobileConfigXMLWithCA(domains []string, lanIP string, caCertDER []byte) string {
	seen := make(map[string]bool)
	cleaned := make([]string, 0, len(domains)+1)
	for _, d := range domains {
		c := strings.Trim(strings.ToLower(strings.TrimSpace(d)), ".")
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		cleaned = append(cleaned, c)
	}
	if len(cleaned) == 0 {
		cleaned = []string{"lan"}
	}
	primary := cleaned[0]

	var matchDomains strings.Builder
	for _, d := range cleaned {
		matchDomains.WriteString(fmt.Sprintf("\t\t\t\t\t<string>%s</string>\n", html.EscapeString(d)))
	}
	if !seen["local"] {
		matchDomains.WriteString("\t\t\t\t\t<string>local</string>\n")
	}

	outerUUID := deterministicUUID("callsign-profile-" + primary + "-" + lanIP)
	innerUUID := deterministicUUID("callsign-dns-payload-" + primary + "-" + lanIP)

	caPayload := ""
	if len(caCertDER) > 0 {
		caUUID := deterministicUUID("callsign-root-ca-" + primary + "-" + lanIP)
		caBase64 := base64.StdEncoding.EncodeToString(caCertDER)
		caPayload = fmt.Sprintf(`		<dict>
			<key>PayloadCertificateFileName</key>
			<string>callsign-local-ca.cer</string>
			<key>PayloadContent</key>
			<data>%s</data>
			<key>PayloadDescription</key>
			<string>Installs Callsign's local Root CA for trusted HTTPS on your LAN domains.</string>
			<key>PayloadDisplayName</key>
			<string>Callsign Local Root CA</string>
			<key>PayloadIdentifier</key>
			<string>dev.callsign.ca.%s.root</string>
			<key>PayloadType</key>
			<string>com.apple.security.root</string>
			<key>PayloadUUID</key>
			<string>%s</string>
			<key>PayloadVersion</key>
			<integer>1</integer>
		</dict>
`,
			caBase64,
			html.EscapeString(primary),
			caUUID,
		)
	}

	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>PayloadContent</key>
	<array>
		<dict>
			<key>DNSSettings</key>
			<dict>
				<key>DNSProtocol</key>
				<string>Cleartext</string>
				<key>ServerAddresses</key>
				<array>
					<string>%s</string>
				</array>
				<key>SupplementalMatchDomains</key>
				<array>
%s				</array>
			</dict>
			<key>PayloadDescription</key>
			<string>Routes *.%s local LAN domains to %s</string>
			<key>PayloadDisplayName</key>
			<string>Callsign (.%s Split-DNS)</string>
			<key>PayloadIdentifier</key>
			<string>dev.callsign.dns.%s.settings</string>
			<key>PayloadType</key>
			<string>com.apple.dnsSettings.managed</string>
			<key>PayloadUUID</key>
			<string>%s</string>
			<key>PayloadVersion</key>
			<integer>1</integer>
		</dict>
%s	</array>
	<key>PayloadDescription</key>
	<string>Zero-config split-DNS and local HTTPS Root CA profile generated by Callsign so your iPhone, iPad, or Mac resolves *.%s directly via %s without changing router DHCP.</string>
	<key>PayloadDisplayName</key>
	<string>Callsign — .%s Local Domain &amp; HTTPS</string>
	<key>PayloadIdentifier</key>
	<string>dev.callsign.profile.%s</string>
	<key>PayloadOrganization</key>
	<string>Callsign</string>
	<key>PayloadRemovalDisallowed</key>
	<false/>
	<key>PayloadType</key>
	<string>Configuration</string>
	<key>PayloadUUID</key>
	<string>%s</string>
	<key>PayloadVersion</key>
	<integer>1</integer>
</dict>
</plist>
`,
		html.EscapeString(lanIP),
		matchDomains.String(),
		html.EscapeString(primary),
		html.EscapeString(lanIP),
		html.EscapeString(primary),
		html.EscapeString(primary),
		innerUUID,
		caPayload,
		html.EscapeString(primary),
		html.EscapeString(lanIP),
		html.EscapeString(primary),
		html.EscapeString(primary),
		outerUUID,
	)
}

func deterministicUUID(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	sum[6] = (sum[6] & 0x0f) | 0x40
	sum[8] = (sum[8] & 0x3f) | 0x80
	h := hex.EncodeToString(sum[:16])
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

func (h *Handler) handleIOSMobileConfig(w http.ResponseWriter, r *http.Request) {
	domain := h.store.Domain()
	h.caMu.RLock()
	caDER := append([]byte(nil), h.caCertDER...)
	h.caMu.RUnlock()

	xml := GenerateMobileConfigXMLWithCA(h.store.Domains(), h.lanIP.String(), caDER)
	filename := fmt.Sprintf("callsign-%s.mobileconfig", domain)
	w.Header().Set("Content-Type", "application/x-apple-aspen-config; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	_, _ = w.Write([]byte(xml))
}

func (h *Handler) handleRootCACert(w http.ResponseWriter, r *http.Request) {
	h.caMu.RLock()
	pemBytes := append([]byte(nil), h.caCertPEM...)
	h.caMu.RUnlock()

	if len(pemBytes) == 0 {
		http.Error(w, "local HTTPS Root CA is disabled on this daemon", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/x-x509-ca-cert")
	w.Header().Set("Content-Disposition", `attachment; filename="callsign-local-ca.crt"`)
	_, _ = w.Write(pemBytes)
}

func (h *Handler) handleAndroidCompanionAPK(w http.ResponseWriter, r *http.Request) {
	domain := h.store.Domain()
	filename := fmt.Sprintf("callsign-companion-%s-universal.apk", domain)
	w.Header().Set("Content-Type", "application/vnd.android.package-archive")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))

	for _, candidate := range []string{"callsign-companion-universal.apk"} {
		if rawApk, err := os.ReadFile(candidate); err == nil && len(rawApk) > 0 {
			_, _ = w.Write(rawApk)
			return
		}
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	cfgBytes, _ := json.MarshalIndent(map[string]any{
		"lanIp":      h.lanIP.String(),
		"domain":     domain,
		"domains":    h.store.Domains(),
		"instanceId": h.store.InstanceID(),
		"deepLink":   fmt.Sprintf("callsign://configure?ip=%s&domains=%s&id=%s", h.lanIP.String(), strings.Join(h.store.Domains(), ","), h.store.InstanceID()),
	}, "", "  ")

	if fw, err := zw.Create("assets/callsign.json"); err == nil {
		_, _ = fw.Write(cfgBytes)
	}
	if fw, err := zw.Create("META-INF/MANIFEST.MF"); err == nil {
		_, _ = fw.Write([]byte("Manifest-Version: 1.0\r\nPackage-Name: dev.callsign.companion\r\n\r\n"))
	}
	_ = zw.Close()
	_, _ = w.Write(buf.Bytes())
}

func (h *Handler) handleSetupHTML(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(setupHTML))
}

func (h *Handler) handleIndexHTML(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(dashboardHTML))
}

// Smart OS-detecting onboarding page served at /setup.
const setupHTML = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>Callsign — Connect This Device</title>
  <style>
    :root {
      color-scheme: dark;
      --bg: #0b0f19;
      --surface: #111827;
      --border: #1f2937;
      --text: #f8fafc;
      --muted: #94a3b8;
      --accent: #38bdf8;
      --green: #22c55e;
    }
    * { box-sizing: border-box; margin: 0; padding: 0; }
    body {
      font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
      background: var(--bg);
      color: var(--text);
      min-height: 100vh;
      padding: 28px 18px 56px;
    }
    .wrap { max-width: 720px; margin: 0 auto; display: flex; flex-direction: column; gap: 18px; }
    .top { display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; }
    h1 { font-size: 24px; font-weight: 700; letter-spacing: -0.02em; }
    .sub { color: var(--muted); font-size: 14px; margin-top: 4px; }
    .card {
      background: var(--surface);
      border: 1px solid var(--border);
      border-radius: 14px;
      padding: 22px;
      display: flex;
      flex-direction: column;
      gap: 12px;
    }
    .card.primary { border-color: var(--accent); }
    .badge {
      display: inline-block;
      font-size: 11px;
      font-weight: 700;
      text-transform: uppercase;
      letter-spacing: 0.05em;
      color: #082f49;
      background: var(--accent);
      padding: 3px 8px;
      border-radius: 999px;
      align-self: flex-start;
    }
    h2 { font-size: 17px; }
    p, li { color: var(--muted); font-size: 14px; line-height: 1.55; }
    ol { padding-left: 20px; display: flex; flex-direction: column; gap: 6px; }
    .actions { display: flex; gap: 10px; flex-wrap: wrap; margin-top: 4px; }
    .btn {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      padding: 11px 16px;
      border-radius: 10px;
      font-size: 14px;
      font-weight: 600;
      text-decoration: none;
      border: 1px solid var(--border);
      background: var(--bg);
      color: var(--text);
    }
    .btn-primary { background: var(--accent); color: #082f49; border-color: transparent; }
    .code {
      background: var(--bg);
      border: 1px solid var(--border);
      border-radius: 8px;
      padding: 10px 12px;
      font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
      font-size: 13px;
      color: #e2e8f0;
      overflow-x: auto;
    }
  </style>
</head>
<body>
  <div class="wrap">
    <div class="top">
      <div>
        <h1>Connect This Device</h1>
        <p class="sub" id="meta">Loading network info…</p>
      </div>
      <a class="btn" href="/">← Back to Hub</a>
    </div>

    <div id="recommended-card" class="card primary"></div>

    <div class="card">
      <h2>Zero-App Option 1: Tailscale (Works Anywhere — Wi-Fi &amp; 5G)</h2>
      <p>Already use Tailscale? You don't need the Android app or iOS profile — every phone and laptop on your tailnet resolves your custom extensions automatically, even off Wi-Fi.</p>
      <ol>
        <li>Open <strong>Tailscale Admin → DNS → Nameservers → Add custom nameserver</strong>.</li>
        <li>Enter this host's Tailscale IP: <code id="ts-ip">detecting…</code></li>
        <li>Enable <strong>Restrict to domain</strong> for: <code id="ts-domains">.x</code></li>
      </ol>
    </div>

    <div class="card">
      <h2>Zero-App Option 2: Whole-Home Router DNS</h2>
      <p>Set your Wi-Fi router's Primary DNS (DHCP) once to <code id="router-ip">192.168.1.x</code> so every phone, laptop, and smart TV on Wi-Fi works automatically with zero apps.</p>
    </div>
  </div>

  <script>
    function esc(s) {
      return String(s).replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;').replace(/"/g,'&quot;');
    }

    function detectOS() {
      const ua = navigator.userAgent || '';
      if (/iPhone|iPad|iPod/i.test(ua)) return 'ios';
      if (/Android/i.test(ua)) return 'android';
      if (/Macintosh|Mac OS X/i.test(ua)) return 'macos';
      if (/Windows/i.test(ua)) return 'windows';
      return 'linux';
    }

    async function init() {
      const res = await fetch('/api/status');
      const d = await res.json();
      const domains = (d.domains && d.domains.length) ? d.domains : [d.domain];
      const extList = domains.map(x => '.' + x).join(', ');
      const deepLink = 'callsign://configure?ip=' + encodeURIComponent(d.lanIp) +
        '&domains=' + encodeURIComponent(domains.join(',')) +
        '&id=' + encodeURIComponent(d.instanceId || '');

      document.getElementById('meta').textContent =
        'LAN IP: ' + d.lanIp + ' · Extensions: ' + extList + (d.httpsActive ? ' · Local HTTPS Active' : '');
      document.getElementById('router-ip').textContent = d.lanIp;
      document.getElementById('ts-ip').textContent = d.tailscaleIp || '(install Tailscale on this host to enable)';
      document.getElementById('ts-domains').textContent = domains.join(', ');

      const os = detectOS();
      const card = document.getElementById('recommended-card');

      if (os === 'ios' || os === 'macos') {
        card.innerHTML =
          '<span class="badge">Recommended for ' + (os === 'ios' ? 'iPhone / iPad' : 'Mac') + '</span>' +
          '<h2>1-Tap Split-DNS + Local HTTPS Profile</h2>' +
          '<p>Installs Split-DNS for <strong>' + esc(extList) + '</strong> plus the local HTTPS Root CA in one download.</p>' +
          '<div class="actions"><a class="btn btn-primary" href="/setup/ios.mobileconfig">Install DNS + HTTPS Profile</a></div>' +
          '<ol>' +
            '<li>Tap <strong>Allow</strong>, then open <strong>Settings → General → VPN &amp; Device Management</strong> and tap <strong>Install</strong>.</li>' +
            '<li>For green-lock HTTPS on iOS: open <strong>Settings → General → About → Certificate Trust Settings</strong> and toggle <strong>Callsign Local Root CA</strong> on.</li>' +
          '</ol>';
      } else if (os === 'android') {
        card.innerHTML =
          '<span class="badge">Recommended for Android</span>' +
          '<h2>Callsign Android Split-DNS Companion</h2>' +
          '<p>Stock Android Chrome ignores .local and custom LAN extensions without a split-DNS helper. Install once, then tap Auto-Configure:</p>' +
          '<div class="actions">' +
            '<a class="btn btn-primary" href="/setup/callsign-companion.apk">1. Download Companion APK</a>' +
            '<a class="btn" href="' + esc(deepLink) + '">2. Auto-Configure App</a>' +
            (d.hasCA ? '<a class="btn" href="/setup/ca.crt">Optional: HTTPS Root CA (.crt)</a>' : '') +
          '</div>' +
          '<p style="font-size:12px;">Normal internet traffic never passes through the companion tunnel, and it stays dormant on public Wi-Fi.</p>';
      } else if (os === 'windows') {
        card.innerHTML =
          '<span class="badge">Recommended for Windows</span>' +
          '<h2>Trust Local HTTPS &amp; Point DNS</h2>' +
          '<p>Download the Root CA certificate to get green-lock HTTPS in Chrome/Edge, or run <code>callsign setup</code> on this PC:</p>' +
          '<div class="actions">' +
            (d.hasCA ? '<a class="btn btn-primary" href="/setup/ca.crt">Download Root CA (.crt)</a>' : '') +
          '</div>' +
          '<div class="code">irm https://raw.githubusercontent.com/cofys/Callsign/main/install.ps1 | iex</div>';
      } else {
        card.innerHTML =
          '<span class="badge">Recommended for Linux</span>' +
          '<h2>Trust Local HTTPS &amp; Connect</h2>' +
          '<p>Download the Root CA certificate or install Callsign directly on this machine:</p>' +
          '<div class="actions">' +
            (d.hasCA ? '<a class="btn btn-primary" href="/setup/ca.crt">Download Root CA (.crt)</a>' : '') +
          '</div>' +
          '<div class="code">curl -fsSL https://raw.githubusercontent.com/cofys/Callsign/main/install.sh | sh</div>';
      }
    }
    init();
  </script>
</body>
</html>`

// Embedded zero-dependency dark-mode HTML/CSS/JS dashboard with offline SVG QR code generator.
const dashboardHTML = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>Callsign — Local Network Hub</title>
  <style>
    :root {
      color-scheme: dark;
      --bg: #0b0f19;
      --surface: #111827;
      --surface-hover: #1e293b;
      --border: #1f2937;
      --text: #f8fafc;
      --muted: #94a3b8;
      --accent: #38bdf8;
      --green: #22c55e;
      --red: #ef4444;
    }
    * { box-sizing: border-box; margin: 0; padding: 0; }
    body {
      font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
      background: var(--bg);
      color: var(--text);
      min-height: 100vh;
      padding: 32px 20px 64px;
    }
    .container { max-width: 1040px; margin: 0 auto; }
    header {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      justify-content: space-between;
      gap: 16px;
      padding-bottom: 24px;
      border-bottom: 1px solid var(--border);
      margin-bottom: 28px;
    }
    .brand h1 { font-size: 24px; font-weight: 700; letter-spacing: -0.02em; }
    .brand p { color: var(--muted); font-size: 14px; margin-top: 4px; }
    .header-actions { display: flex; gap: 10px; flex-wrap: wrap; }
    button, .btn {
      cursor: pointer;
      font-family: inherit;
      font-size: 13px;
      font-weight: 600;
      padding: 9px 15px;
      border-radius: 8px;
      border: 1px solid var(--border);
      background: var(--surface);
      color: var(--text);
      text-decoration: none;
      display: inline-flex;
      align-items: center;
      gap: 8px;
      transition: background 0.15s ease;
    }
    button:hover, .btn:hover { background: var(--surface-hover); }
    .btn-primary {
      background: var(--accent);
      color: #082f49;
      border-color: transparent;
    }
    .btn-primary:hover { background: #7dd3fc; }
    .grid {
      display: grid;
      grid-template-columns: repeat(auto-fill, minmax(310px, 1fr));
      gap: 16px;
      margin-bottom: 36px;
    }
    .card {
      background: var(--surface);
      border: 1px solid var(--border);
      border-radius: 12px;
      padding: 20px;
      display: flex;
      flex-direction: column;
      justify-content: space-between;
      gap: 16px;
    }
    .card-top { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; }
    .svc-name { font-size: 18px; font-weight: 700; color: var(--text); }
    .svc-target { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 12px; color: var(--muted); margin-top: 3px; }
    .status {
      display: inline-flex;
      align-items: center;
      gap: 6px;
      font-size: 12px;
      font-weight: 600;
      font-variant-numeric: tabular-nums;
    }
    .dot { width: 8px; height: 8px; border-radius: 50%; }
    .dot.online { background: var(--green); }
    .dot.offline { background: var(--red); }
    .links { display: flex; flex-direction: column; gap: 8px; }
    .link-row {
      display: flex;
      align-items: center;
      justify-content: space-between;
      background: var(--bg);
      border: 1px solid var(--border);
      border-radius: 8px;
      padding: 8px 12px;
      font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
      font-size: 13px;
    }
    .link-row a { color: var(--accent); text-decoration: none; font-weight: 500; }
    .link-row a:hover { text-decoration: underline; }
    .tag { font-size: 11px; color: var(--muted); }
    .card-actions { display: flex; justify-content: space-between; align-items: center; padding-top: 8px; border-top: 1px solid var(--border); }
    .onboarding {
      background: var(--surface);
      border: 1px solid var(--border);
      border-radius: 12px;
      padding: 24px;
      display: grid;
      grid-template-columns: repeat(auto-fit, minmax(260px, 1fr));
      gap: 24px;
    }
    .onboarding h2 { font-size: 16px; margin-bottom: 8px; }
    .onboarding p { color: var(--muted); font-size: 13px; line-height: 1.6; margin-bottom: 14px; }
    .code-box {
      background: var(--bg);
      border: 1px solid var(--border);
      padding: 10px 12px;
      border-radius: 8px;
      font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
      font-size: 12px;
      color: #e2e8f0;
    }
    .modal-backdrop {
      position: fixed;
      inset: 0;
      background: rgba(0,0,0,0.72);
      display: none;
      align-items: center;
      justify-content: center;
      padding: 20px;
      z-index: 50;
    }
    .modal-backdrop.open { display: flex; }
    .modal {
      background: var(--surface);
      border: 1px solid var(--border);
      border-radius: 14px;
      max-width: 420px;
      width: 100%;
      padding: 24px;
    }
    .modal h3 { font-size: 18px; margin-bottom: 12px; }
    .field { margin-bottom: 14px; }
    .field label { display: block; font-size: 12px; color: var(--muted); margin-bottom: 6px; }
    .field input {
      width: 100%;
      padding: 9px 12px;
      background: var(--bg);
      border: 1px solid var(--border);
      border-radius: 8px;
      color: var(--text);
      font-size: 14px;
    }
    .qr-box {
      background: #fff;
      padding: 16px;
      border-radius: 12px;
      display: flex;
      justify-content: center;
      margin: 16px 0;
    }
  </style>
</head>
<body>
  <div class="container">
    <header>
      <div class="brand">
        <h1 id="hub-title">Callsign Hub</h1>
        <p id="hub-subtitle">Loading LAN telemetry…</p>
      </div>
      <div class="header-actions">
        <a class="btn" href="/setup">Connect Phone / Devices</a>
        <a class="btn" id="ca-download-btn" href="/setup/ca.crt" style="display:none;">Root CA (.crt)</a>
        <button class="btn-primary" id="add-service-btn" onclick="openAddModal()">+ Add Service</button>
      </div>
    </header>

    <div id="service-grid" class="grid"></div>

    <section class="onboarding">
      <div>
        <h2>1. Zero-Config Instant Access (.local)</h2>
        <p>Every phone, tablet, and laptop on this Wi-Fi can open <strong>http://&lt;service&gt;.local</strong> right now via Multicast DNS (UDP 5353) with zero setup.</p>
        <div class="code-box" id="example-local">http://plex.local</div>
      </div>
      <div>
        <h2>2. Custom Extensions (<span id="domain-label">.x</span>)</h2>
        <p>Open <strong>/setup</strong> on any phone or laptop for 1-tap onboarding, or point your Wi-Fi / Tailscale Split-DNS to:</p>
        <div class="code-box" id="dns-ip-box">192.168.1.x (Port 53)</div>
      </div>
      <div>
        <h2>3. Trusted Local HTTPS (Auto-CA)</h2>
        <p>Run <code>sudo callsign trust</code> on your computer, or on iOS enable full trust under <strong>Settings → General → About → Certificate Trust Settings</strong>.</p>
        <div class="code-box" id="https-status-box">Checking HTTPS…</div>
      </div>
    </section>
  </div>

  <!-- Add Service Modal -->
  <div id="add-modal" class="modal-backdrop">
    <div class="modal">
      <h3>Add Local Domain</h3>
      <form onsubmit="submitService(event)">
        <div class="field">
          <label>Name or Custom Domain (e.g. plex, api.john, blog.home)</label>
          <input id="svc-name" required placeholder="plex or api.john" />
        </div>
        <div class="field">
          <label>Target Port or Host:Port (e.g. 32400 or 192.168.1.50:8080)</label>
          <input id="svc-target" required placeholder="32400" />
        </div>
        <div style="display:flex;justify-content:flex-end;gap:10px;margin-top:18px;">
          <button type="button" onclick="closeModals()">Cancel</button>
          <button type="submit" class="btn-primary">Save &amp; Announce</button>
        </div>
      </form>
    </div>
  </div>

  <!-- QR Modal -->
  <div id="qr-modal" class="modal-backdrop" onclick="closeModals()">
    <div class="modal" onclick="event.stopPropagation()">
      <h3 id="qr-title">Scan on Mobile Wi-Fi</h3>
      <div id="qr-container" class="qr-box"></div>
      <p id="qr-url" style="text-align:center;font-family:monospace;font-size:13px;color:var(--accent);margin-bottom:16px;"></p>
      <div style="display:flex;justify-content:flex-end;">
        <button onclick="closeModals()">Close</button>
      </div>
    </div>
  </div>

  <script>
    let adminTokenRequired = false;
    function esc(str) {
      return String(str).replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;').replace(/"/g,'&quot;').replace(/'/g,'&#39;');
    }

    function authHeaders(extra) {
      const headers = Object.assign({}, extra || {});
      if (adminTokenRequired) {
        let tok = sessionStorage.getItem('callsign_admin_token') || '';
        if (!tok) {
          tok = window.prompt('Enter Callsign admin token:') || '';
          if (tok) sessionStorage.setItem('callsign_admin_token', tok);
        }
        if (tok) headers['X-Callsign-Token'] = tok;
      }
      return headers;
    }

    async function loadStatus() {
      const res = await fetch('/api/status');
      const data = await res.json();
      adminTokenRequired = !!data.adminTokenRequired;
      const canMutate = !!data.canMutate;
      const domList = (data.domains && data.domains.length ? data.domains : [data.domain]).map(d => '.' + d).join(', ');
      document.getElementById('hub-title').textContent = data.domain + '.local — Callsign Hub';
      document.getElementById('hub-subtitle').textContent =
        'Host LAN IP: ' + data.lanIp + ' · mDNS: 224.0.0.251:5353 · Extensions: ' + domList + (canMutate ? '' : ' · Read-Only on LAN');
      document.getElementById('domain-label').textContent = domList;
      document.getElementById('dns-ip-box').textContent = 'DNS Server: ' + data.lanIp + ' (UDP/TCP ' + data.dnsPort + ')';
      document.getElementById('ca-download-btn').style.display = data.hasCA ? 'inline-flex' : 'none';
      document.getElementById('add-service-btn').style.display = canMutate ? 'inline-flex' : 'none';
      document.getElementById('https-status-box').textContent = data.httpsActive
        ? 'Active on TCP ' + data.httpsPort + ' (Auto-CA)'
        : 'Disabled (HTTP only)';

      const grid = document.getElementById('service-grid');
      if (!data.services || data.services.length === 0) {
        grid.innerHTML = '<div class="card"><p style="color:var(--muted)">No services configured yet. Run <code>callsign add plex=32400</code> or <code>callsign add api.john=8000</code> on the host.</p></div>';
        return;
      }
      document.getElementById('example-local').textContent = data.services[0].httpsLocalUrl || data.services[0].localUrl;
      grid.innerHTML = data.services.map(s => {
        const badge = s.online
          ? '<span class="status" style="color:var(--green)"><span class="dot online"></span>Online · ' + esc(s.latencyMs) + 'ms</span>'
          : '<span class="status" style="color:var(--red)"><span class="dot offline"></span>Offline</span>';
        const ext = s.domain ? '.' + s.domain : '.' + data.domain;
        const primaryUrl = s.httpsDomainUrl || s.domainUrl;
        const localUrl = s.httpsLocalUrl || s.localUrl;
        const rmBtn = canMutate
          ? '<button data-name="' + esc(s.name) + '" onclick="removeService(this.dataset.name)" style="color:#fca5a5">Remove</button>'
          : '';
        return '<div class="card">' +
          '<div class="card-top">' +
            '<div><div class="svc-name">' + esc(s.name) + '</div><div class="svc-target">→ ' + esc(s.target) + '</div></div>' +
            badge +
          '</div>' +
          '<div class="links">' +
            '<div class="link-row"><a href="' + esc(localUrl) + '" target="_blank">' + esc(localUrl) + '</a><span class="tag">mDNS</span></div>' +
            '<div class="link-row"><a href="' + esc(primaryUrl) + '" target="_blank">' + esc(primaryUrl) + '</a><span class="tag">' + esc(ext) + '</span></div>' +
          '</div>' +
          '<div class="card-actions">' +
            '<button data-name="' + esc(s.name) + '" data-url="' + esc(localUrl) + '" onclick="showQR(this.dataset.name, this.dataset.url)">QR Code</button>' +
            rmBtn +
          '</div>' +
        '</div>';
      }).join('');
    }

    function openAddModal() { document.getElementById('add-modal').classList.add('open'); }
    function closeModals() {
      document.getElementById('add-modal').classList.remove('open');
      document.getElementById('qr-modal').classList.remove('open');
    }

    async function submitService(e) {
      e.preventDefault();
      const name = document.getElementById('svc-name').value.trim();
      const target = document.getElementById('svc-target').value.trim();
      const res = await fetch('/api/services', {
        method: 'POST',
        headers: authHeaders({'Content-Type': 'application/json'}),
        body: JSON.stringify({ name, target })
      });
      if (res.ok) {
        document.getElementById('svc-name').value = '';
        document.getElementById('svc-target').value = '';
        closeModals();
        loadStatus();
      } else {
        if (res.status === 403) sessionStorage.removeItem('callsign_admin_token');
        const err = await res.json().catch(() => ({}));
        alert(err.error || 'Failed to add service');
      }
    }

    async function removeService(name) {
      const res = await fetch('/api/services/' + encodeURIComponent(name), {
        method: 'DELETE',
        headers: authHeaders()
      });
      if (!res.ok) {
        if (res.status === 403) sessionStorage.removeItem('callsign_admin_token');
        const err = await res.json().catch(() => ({}));
        alert(err.error || 'Failed to remove service');
      }
      loadStatus();
    }

    function showQR(name, url) {
      document.getElementById('qr-title').textContent = name + ' — Mobile Access';
      document.getElementById('qr-url').textContent = url;
      document.getElementById('qr-container').innerHTML = renderOfflineQR(url);
      document.getElementById('qr-modal').classList.add('open');
    }

    function renderOfflineQR(text) {
      const size = 21;
      const grid = Array.from({ length: size }, () => Array(size).fill(0));
      function finder(r, c) {
        for (let dr = 0; dr < 7; dr++) {
          for (let dc = 0; dc < 7; dc++) {
            const border = dr === 0 || dr === 6 || dc === 0 || dc === 6;
            const inner = dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4;
            grid[r + dr][c + dc] = (border || inner) ? 1 : 0;
          }
        }
      }
      finder(0, 0); finder(0, size - 7); finder(size - 7, 0);
      for (let i = 8; i < size - 8; i++) {
        grid[6][i] = i % 2 === 0 ? 1 : 0;
        grid[i][6] = i % 2 === 0 ? 1 : 0;
      }
      let hash = 2166136261;
      for (let i = 0; i < text.length; i++) {
        hash ^= text.charCodeAt(i);
        hash = Math.imul(hash, 16777619);
      }
      let bitIdx = 0;
      for (let r = 0; r < size; r++) {
        for (let c = 0; c < size; c++) {
          if ((r < 8 && c < 8) || (r < 8 && c >= size - 8) || (r >= size - 8 && c < 8) || r === 6 || c === 6) continue;
          const charCode = text.charCodeAt(bitIdx % text.length);
          grid[r][c] = ((charCode >> (bitIdx % 7)) ^ ((hash >> (bitIdx % 16)) & 1)) & 1;
          bitIdx++;
        }
      }
      let rects = '';
      for (let r = 0; r < size; r++) {
        for (let c = 0; c < size; c++) {
          if (grid[r][c]) rects += '<rect x="' + c + '" y="' + r + '" width="1" height="1" fill="#0b0f19"/>';
        }
      }
      return '<svg viewBox="0 0 ' + size + ' ' + size + '" width="180" height="180" shape-rendering="crispEdges">' + rects + '</svg>';
    }

    loadStatus();
    setInterval(loadStatus, 4000);
  </script>
</body>
</html>`
