package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

const (
	DefaultConfigPath = "callsign.yaml"
	DefaultDomain     = "x"
	DefaultHTTPPort   = 80
	DefaultHTTPSPort  = 443
	DefaultDNSPort    = 53
	DefaultAdminPort  = 43199
	DefaultAdminAddr  = "127.0.0.1:43199"
)

var validNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Service represents a single named LAN service and its upstream target.
// Name may be a bare label ("plex") bound to the primary domain, or a dotted
// hostname ("api.john") bound to its own custom extension ("john").
type Service struct {
	Name      string `yaml:"name" json:"name"`
	Domain    string `yaml:"domain,omitempty" json:"domain,omitempty"`
	TargetURL string `yaml:"target" json:"target"`
	HostPort  string `yaml:"-" json:"hostPort"`
}

// Label returns the leftmost hostname label ("api" for "api.john", "plex" for "plex").
func (s Service) Label() string {
	if idx := strings.IndexByte(s.Name, '.'); idx > 0 {
		return s.Name[:idx]
	}
	return s.Name
}

// EffectiveDomain returns the service's explicit custom extension if set,
// otherwise the daemon's primary domain.
func (s Service) EffectiveDomain(primaryDomain string) string {
	if s.Domain != "" {
		return s.Domain
	}
	return NormalizeDomain(primaryDomain)
}

// FQDN returns the full custom-extension hostname (e.g. "api.john" or "plex.x").
func (s Service) FQDN(primaryDomain string) string {
	if s.Domain != "" {
		return s.Label() + "." + s.Domain
	}
	return s.Name + "." + NormalizeDomain(primaryDomain)
}

// LocalFQDN returns the mDNS .local hostname (e.g. "api.local" or "plex.local").
func (s Service) LocalFQDN() string {
	return s.Label() + ".local"
}

// PeerConfig is a statically configured sibling Callsign daemon: another
// instance on the LAN that owns a different custom domain. Peers are also
// discovered automatically at runtime; static entries cover peers that
// live outside the scanned subnet or on non-standard HTTP ports' networks.
type PeerConfig struct {
	IP     string `yaml:"ip" json:"ip"`
	Domain string `yaml:"domain" json:"domain"`
}

// FileConfig is the on-disk YAML representation of callsign.yaml.
type FileConfig struct {
	InstanceID        string            `yaml:"instance_id,omitempty" json:"instance_id,omitempty"`
	Domain            string            `yaml:"domain" json:"domain"`
	Domains           []string          `yaml:"domains,omitempty" json:"domains,omitempty"`
	HTTPPort          int               `yaml:"http_port" json:"http_port"`
	HTTPSPort         int               `yaml:"https_port,omitempty" json:"https_port,omitempty"`
	NoHTTPS           bool              `yaml:"no_https,omitempty" json:"no_https,omitempty"`
	CADir             string            `yaml:"ca_dir,omitempty" json:"ca_dir,omitempty"`
	DNSPort           int               `yaml:"dns_port" json:"dns_port"`
	NoDNS             bool              `yaml:"no_dns,omitempty" json:"no_dns,omitempty"`
	NoHosts           bool              `yaml:"no_hosts,omitempty" json:"no_hosts,omitempty"`
	AllowLANMutations bool              `yaml:"allow_lan_mutations,omitempty" json:"allow_lan_mutations,omitempty"`
	AdminToken        string            `yaml:"admin_token,omitempty" json:"admin_token,omitempty"`
	NoPeerDiscovery   bool              `yaml:"no_peer_discovery,omitempty" json:"no_peer_discovery,omitempty"`
	PeerSecret        string            `yaml:"peer_secret,omitempty" json:"peer_secret,omitempty"`
	Upstreams         []string          `yaml:"upstreams,omitempty" json:"upstreams,omitempty"`
	Peers             []PeerConfig      `yaml:"peers,omitempty" json:"peers,omitempty"`
	Services          map[string]string `yaml:"services" json:"services"`
}

// Store holds the thread-safe runtime configuration and active service mappings.
type Store struct {
	mu                sync.RWMutex
	path              string
	instanceID        string
	domain            string
	domains           []string
	httpPort          int
	httpsPort         int
	noHTTPS           bool
	caDir             string
	dnsPort           int
	noDNS             bool
	noHosts           bool
	allowLANMutations bool
	adminToken        string
	noPeerDiscovery   bool
	peerSecret        string
	upstreams         []string
	peers             []PeerConfig
	services          map[string]Service
	onChange          []func()
}

func generateInstanceID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "callsign-fallback-instance-id"
	}
	return "cs-" + hex.EncodeToString(b)
}

// NewStore creates a new thread-safe configuration store backed by path.
func NewStore(path string) *Store {
	if strings.TrimSpace(path) == "" {
		path = DefaultConfigPath
	}
	return &Store{
		path:       path,
		instanceID: generateInstanceID(),
		domain:     DefaultDomain,
		domains:    []string{DefaultDomain},
		httpPort:   DefaultHTTPPort,
		httpsPort:  DefaultHTTPSPort,
		dnsPort:    DefaultDNSPort,
		upstreams:  []string{"1.1.1.1:53", "8.8.8.8:53"},
		services:   make(map[string]Service),
	}
}

// OnChange registers a callback invoked whenever services or domain settings change.
func (s *Store) OnChange(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onChange = append(s.onChange, fn)
}

func (s *Store) notify() {
	s.mu.RLock()
	callbacks := append([]func(){}, s.onChange...)
	s.mu.RUnlock()
	for _, fn := range callbacks {
		fn()
	}
}

func (s *Store) addDomainLocked(d string) {
	clean := NormalizeDomain(d)
	for _, existing := range s.domains {
		if existing == clean {
			return
		}
	}
	s.domains = append(s.domains, clean)
}

func (s *Store) domainsLocked() []string {
	out := make([]string, 0, len(s.domains)+1)
	seen := make(map[string]bool, len(s.domains)+1)
	add := func(d string) {
		clean := strings.Trim(strings.ToLower(strings.TrimSpace(d)), ".")
		if clean == "" || seen[clean] {
			return
		}
		seen[clean] = true
		out = append(out, clean)
	}
	add(s.domain)
	for _, d := range s.domains {
		add(d)
	}
	for _, svc := range s.services {
		if svc.Domain != "" {
			add(svc.Domain)
		}
	}
	return out
}

// Load reads the YAML configuration from disk if it exists.
func (s *Store) Load() error {
	s.mu.Lock()
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
		return fmt.Errorf("read config %s: %w", s.path, err)
	}

	var fc FileConfig
	if err := yaml.Unmarshal(data, &fc); err != nil {
		s.mu.Unlock()
		return fmt.Errorf("parse yaml %s: %w", s.path, err)
	}

	if strings.TrimSpace(fc.InstanceID) != "" {
		s.instanceID = strings.TrimSpace(fc.InstanceID)
	}
	if fc.Domain != "" {
		s.domain = NormalizeDomain(fc.Domain)
		s.domains = []string{s.domain}
	}
	for _, d := range fc.Domains {
		if strings.TrimSpace(d) != "" {
			s.addDomainLocked(d)
		}
	}
	if fc.HTTPPort > 0 {
		s.httpPort = fc.HTTPPort
	}
	if fc.HTTPSPort > 0 {
		s.httpsPort = fc.HTTPSPort
	}
	s.noHTTPS = fc.NoHTTPS
	if strings.TrimSpace(fc.CADir) != "" {
		s.caDir = strings.TrimSpace(fc.CADir)
	}
	if fc.DNSPort > 0 {
		s.dnsPort = fc.DNSPort
	}
	s.noDNS = fc.NoDNS
	s.noHosts = fc.NoHosts
	s.allowLANMutations = fc.AllowLANMutations
	s.adminToken = strings.TrimSpace(fc.AdminToken)
	s.noPeerDiscovery = fc.NoPeerDiscovery
	s.peerSecret = strings.TrimSpace(fc.PeerSecret)
	if len(fc.Upstreams) > 0 {
		s.upstreams = fc.Upstreams
	}
	for _, p := range fc.Peers {
		ip := strings.TrimSpace(p.IP)
		dom := NormalizeDomain(p.Domain)
		if ip != "" && dom != "" {
			s.peers = append(s.peers, PeerConfig{IP: ip, Domain: dom})
		}
	}

	for rawName, rawTarget := range fc.Services {
		svc, err := ParseServicePair(rawName + "=" + rawTarget)
		if err != nil {
			s.mu.Unlock()
			return fmt.Errorf("invalid service %q in %s: %w", rawName, s.path, err)
		}
		s.services[svc.Name] = svc
		if svc.Domain != "" {
			s.addDomainLocked(svc.Domain)
		}
	}
	s.mu.Unlock()
	return nil
}

// Save atomically persists the current configuration to callsign.yaml.
func (s *Store) Save() error {
	s.mu.RLock()
	allDomains := s.domainsLocked()
	var extraDomains []string
	if len(allDomains) > 1 {
		extraDomains = allDomains
	}
	fc := FileConfig{
		InstanceID:        s.instanceID,
		Domain:            s.domain,
		Domains:           extraDomains,
		HTTPPort:          s.httpPort,
		HTTPSPort:         s.httpsPort,
		NoHTTPS:           s.noHTTPS,
		CADir:             s.caDir,
		DNSPort:           s.dnsPort,
		NoDNS:             s.noDNS,
		NoHosts:           s.noHosts,
		AllowLANMutations: s.allowLANMutations,
		AdminToken:        s.adminToken,
		NoPeerDiscovery:   s.noPeerDiscovery,
		PeerSecret:        s.peerSecret,
		Upstreams:         append([]string{}, s.upstreams...),
		Peers:             append([]PeerConfig{}, s.peers...),
		Services:          make(map[string]string, len(s.services)),
	}
	for k, v := range s.services {
		fc.Services[k] = v.TargetURL
	}
	path := s.path
	s.mu.RUnlock()

	out, err := yaml.Marshal(&fc)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}

	dir := filepath.Dir(path)
	if dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", dir, err)
		}
	}

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename temp config: %w", err)
	}
	return nil
}

// SetRuntimeFlags overrides runtime settings from CLI flags.
// domain accepts a single suffix ("x") or comma-separated list ("x,home,john").
func (s *Store) SetRuntimeFlags(domain string, httpPort, dnsPort int, noDNS, noHosts bool) {
	s.mu.Lock()
	if strings.TrimSpace(domain) != "" {
		parts := strings.Split(domain, ",")
		firstSet := false
		for _, p := range parts {
			clean := strings.Trim(strings.ToLower(strings.TrimSpace(p)), ".")
			if clean == "" {
				continue
			}
			if !firstSet {
				s.domain = clean
				firstSet = true
			}
			s.addDomainLocked(clean)
		}
	}
	if httpPort > 0 {
		s.httpPort = httpPort
	}
	if dnsPort > 0 {
		s.dnsPort = dnsPort
	}
	s.noDNS = noDNS
	s.noHosts = noHosts
	s.mu.Unlock()
}

// SetHTTPSFlags overrides local HTTPS and Auto-CA settings from CLI flags.
func (s *Store) SetHTTPSFlags(httpsPort int, noHTTPS bool, caDir string) {
	s.mu.Lock()
	if httpsPort > 0 {
		s.httpsPort = httpsPort
	}
	if noHTTPS {
		s.noHTTPS = true
	}
	if strings.TrimSpace(caDir) != "" {
		s.caDir = strings.TrimSpace(caDir)
	}
	s.mu.Unlock()
}

// SetSecurityFlags overrides LAN mutation and peer-discovery security settings from CLI flags.
func (s *Store) SetSecurityFlags(allowLANMutations bool, adminToken string, noPeerDiscovery bool, peerSecret string) {
	s.mu.Lock()
	if allowLANMutations {
		s.allowLANMutations = true
	}
	if strings.TrimSpace(adminToken) != "" {
		s.adminToken = strings.TrimSpace(adminToken)
	}
	if noPeerDiscovery {
		s.noPeerDiscovery = true
	}
	if strings.TrimSpace(peerSecret) != "" {
		s.peerSecret = strings.TrimSpace(peerSecret)
	}
	s.mu.Unlock()
}

// AddDomain registers an additional custom local domain extension on this daemon.
func (s *Store) AddDomain(domain string) {
	clean := strings.Trim(strings.ToLower(strings.TrimSpace(domain)), ".")
	if clean == "" {
		return
	}
	s.mu.Lock()
	s.addDomainLocked(clean)
	s.mu.Unlock()
	s.notify()
}

// Upsert adds or updates a service mapping and notifies listeners.
// If the service specifies a custom extension (e.g. "api.john"), that extension
// is automatically registered as an active domain on the daemon.
func (s *Store) Upsert(svc Service) {
	s.mu.Lock()
	s.services[svc.Name] = svc
	if svc.Domain != "" {
		s.addDomainLocked(svc.Domain)
	}
	s.mu.Unlock()
	s.notify()
}

// Remove deletes a service by name and returns true if it existed.
func (s *Store) Remove(name string) bool {
	clean := strings.ToLower(strings.TrimSpace(name))
	s.mu.Lock()
	_, ok := s.services[clean]
	if ok {
		delete(s.services, clean)
	}
	s.mu.Unlock()
	if ok {
		s.notify()
	}
	return ok
}

// Get finds a service by exact key ("plex" or "api.john").
func (s *Store) Get(name string) (Service, bool) {
	clean := strings.ToLower(strings.TrimSpace(name))
	s.mu.RLock()
	defer s.mu.RUnlock()
	svc, ok := s.services[clean]
	return svc, ok
}

// ResolveHost resolves an incoming HTTP Host or DNS name (without trailing dot),
// such as "plex.x", "api.john", or "plex.local", to its matching Service.
func (s *Store) ResolveHost(host string) (Service, bool) {
	h := strings.Trim(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "" {
		return Service{}, false
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	// 1. Exact key match (covers "api.john" and bare "plex")
	if svc, ok := s.services[h]; ok {
		return svc, true
	}

	// 2. .local mDNS hostname ("plex.local" or "api.local")
	if strings.HasSuffix(h, ".local") {
		sub := strings.TrimSuffix(h, ".local")
		if svc, ok := s.services[sub]; ok {
			return svc, true
		}
		names := make([]string, 0, len(s.services))
		for k := range s.services {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			svc := s.services[k]
			if svc.Label() == sub {
				return svc, true
			}
		}
		return Service{}, false
	}

	// 3. Active custom domains ("plex.x", "api.john", etc.)
	for _, dom := range s.domainsLocked() {
		suffix := "." + dom
		if strings.HasSuffix(h, suffix) {
			sub := strings.TrimSuffix(h, suffix)
			if svc, ok := s.services[sub+"."+dom]; ok {
				return svc, true
			}
			if dom == s.domain {
				if svc, ok := s.services[sub]; ok && svc.Domain == "" {
					return svc, true
				}
			}
		}
	}

	return Service{}, false
}

// List returns all registered services sorted alphabetically by name.
func (s *Store) List() []Service {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Service, 0, len(s.services))
	for _, svc := range s.services {
		out = append(out, svc)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out
}

// InstanceID returns the unique cryptographic identifier of this Callsign daemon instance.
func (s *Store) InstanceID() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.instanceID
}

// Domain returns the primary configured local domain suffix (without leading/trailing dots).
func (s *Store) Domain() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.domain
}

// Domains returns all active custom local domain extensions owned by this daemon,
// starting with the primary domain.
func (s *Store) Domains() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.domainsLocked()
}

// HTTPPort returns the configured HTTP reverse proxy port.
func (s *Store) HTTPPort() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.httpPort
}

// HTTPSPort returns the configured HTTPS reverse proxy port (default 443).
func (s *Store) HTTPSPort() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.httpsPort
}

// NoHTTPS returns true if the built-in local HTTPS listener is disabled.
func (s *Store) NoHTTPS() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.noHTTPS
}

// CADir returns the configured directory for the local Root CA (empty means default).
func (s *Store) CADir() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.caDir
}

// DNSPort returns the configured DNS server port.
func (s *Store) DNSPort() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.dnsPort
}

// NoDNS returns true if the authoritative DNS server is disabled.
func (s *Store) NoDNS() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.noDNS
}

// NoHosts returns true if /etc/hosts synchronization is disabled.
func (s *Store) NoHosts() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.noHosts
}

// AllowLANMutations returns true if non-loopback LAN clients may mutate services without a token.
func (s *Store) AllowLANMutations() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.allowLANMutations
}

// AdminToken returns the configured admin token for remote/LAN dashboard mutations.
func (s *Store) AdminToken() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.adminToken
}

// NoPeerDiscovery returns true if automatic LAN /24 peer scanning is disabled.
func (s *Store) NoPeerDiscovery() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.noPeerDiscovery
}

// PeerSecret returns the shared HMAC secret used to authenticate sibling daemons.
func (s *Store) PeerSecret() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.peerSecret
}

// Upstreams returns the configured upstream DNS resolvers.
func (s *Store) Upstreams() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string{}, s.upstreams...)
}

// Peers returns the statically configured sibling daemons.
func (s *Store) Peers() []PeerConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]PeerConfig{}, s.peers...)
}

// Path returns the file path of the configuration file.
func (s *Store) Path() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.path
}

// NormalizeDomain strips leading/trailing dots and lowercases a TLD/suffix.
func NormalizeDomain(d string) string {
	d = strings.ToLower(strings.TrimSpace(d))
	d = strings.Trim(d, ".")
	if d == "" {
		return DefaultDomain
	}
	return d
}

// ParseServicePair parses a CLI or API mapping like "plex=32400", "api.john=8000",
// "nas=192.168.1.50:8080", or "app=http://10.0.0.5:9000".
func ParseServicePair(expr string) (Service, error) {
	parts := strings.SplitN(strings.TrimSpace(expr), "=", 2)
	if len(parts) != 2 {
		return Service{}, fmt.Errorf("expected format <name>=<target>, got %q", expr)
	}
	return NewService(parts[0], parts[1])
}

func isAdminControlTarget(host string, port int) bool {
	if port != DefaultAdminPort {
		return false
	}
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || h == "localhost" || h == "0.0.0.0" || h == "::" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) {
		return true
	}
	return false
}

// NewService validates name (bare label like "plex" or dotted "<label>.<ext>" like "api.john")
// and normalizes target into a full HTTP/HTTPS URL and host:port.
func NewService(name, target string) (Service, error) {
	cleanName := strings.Trim(strings.ToLower(strings.TrimSpace(name)), ".")
	if cleanName == "" {
		return Service{}, errors.New("service name cannot be empty")
	}

	var explicitDomain string
	if strings.Contains(cleanName, ".") {
		labels := strings.Split(cleanName, ".")
		for _, lbl := range labels {
			if !validNameRe.MatchString(lbl) {
				return Service{}, fmt.Errorf("invalid service hostname %q (use lowercase alphanumeric labels separated by dots)", name)
			}
		}
		explicitDomain = strings.Join(labels[1:], ".")
		if explicitDomain == "local" {
			cleanName = labels[0]
			explicitDomain = ""
		}
	} else if !validNameRe.MatchString(cleanName) {
		return Service{}, fmt.Errorf("invalid service name %q (use lowercase alphanumeric and hyphens)", name)
	}

	rawTarget := strings.TrimSpace(target)
	if rawTarget == "" {
		return Service{}, errors.New("target cannot be empty")
	}

	// Case 1: Bare port number like "3100" -> "http://127.0.0.1:3100"
	if port, err := strconv.Atoi(rawTarget); err == nil {
		if port < 1 || port > 65535 {
			return Service{}, fmt.Errorf("port %d out of range (1-65535)", port)
		}
		if isAdminControlTarget("127.0.0.1", port) {
			return Service{}, fmt.Errorf("target 127.0.0.1:%d is reserved for Callsign's local admin socket", port)
		}
		hostPort := fmt.Sprintf("127.0.0.1:%d", port)
		return Service{
			Name:      cleanName,
			Domain:    explicitDomain,
			TargetURL: "http://" + hostPort,
			HostPort:  hostPort,
		}, nil
	}

	// Case 2: ":3100" shorthand
	if strings.HasPrefix(rawTarget, ":") {
		port, err := strconv.Atoi(strings.TrimPrefix(rawTarget, ":"))
		if err != nil || port < 1 || port > 65535 {
			return Service{}, fmt.Errorf("invalid port shorthand %q", rawTarget)
		}
		if isAdminControlTarget("127.0.0.1", port) {
			return Service{}, fmt.Errorf("target 127.0.0.1:%d is reserved for Callsign's local admin socket", port)
		}
		hostPort := fmt.Sprintf("127.0.0.1:%d", port)
		return Service{
			Name:      cleanName,
			Domain:    explicitDomain,
			TargetURL: "http://" + hostPort,
			HostPort:  hostPort,
		}, nil
	}

	// Case 3: Full URL or host:port
	fullURL := rawTarget
	if !strings.Contains(fullURL, "://") {
		fullURL = "http://" + fullURL
	}

	parsed, err := url.Parse(fullURL)
	if err != nil || parsed.Host == "" {
		return Service{}, fmt.Errorf("invalid target URL %q", target)
	}

	host, portStr, err := net.SplitHostPort(parsed.Host)
	if err != nil {
		host = parsed.Host
		if parsed.Scheme == "https" {
			portStr = "443"
		} else {
			portStr = "80"
		}
	}
	if host == "" || host == "localhost" {
		host = "127.0.0.1"
	}
	portNum, err := strconv.Atoi(portStr)
	if err != nil || portNum < 1 || portNum > 65535 {
		return Service{}, fmt.Errorf("invalid target port %q", portStr)
	}
	if isAdminControlTarget(host, portNum) {
		return Service{}, fmt.Errorf("target %s:%d is reserved for Callsign's local admin socket", host, portNum)
	}

	hostPort := net.JoinHostPort(host, strconv.Itoa(portNum))
	normalizedURL := fmt.Sprintf("%s://%s", parsed.Scheme, hostPort)

	return Service{
		Name:      cleanName,
		Domain:    explicitDomain,
		TargetURL: normalizedURL,
		HostPort:  hostPort,
	}, nil
}
