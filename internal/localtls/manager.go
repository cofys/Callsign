package localtls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/cofys/callsign/internal/config"
)

const (
	// Apple iOS/macOS strictly reject leaf certificates valid longer than 398 days.
	leafValidDays      = 365
	leafRenewThreshold = 30 * 24 * time.Hour
	maxCachedLeafCerts = 256
)

type cachedCert struct {
	tlsCert  *tls.Certificate
	notAfter time.Time
}

// Manager dynamically mints and caches ECDSA P-256 leaf certificates signed by
// Callsign's local Root CA for any authorized local hostname owned by the daemon.
type Manager struct {
	ca          *CA
	store       *config.Store
	lanIP       net.IP
	tailscaleIP net.IP

	mu    sync.RWMutex
	cache map[string]cachedCert
}

// NewManager creates a dynamic TLS certificate manager backed by ca and store.
func NewManager(ca *CA, store *config.Store, lanIP, tailscaleIP net.IP) *Manager {
	return &Manager{
		ca:          ca,
		store:       store,
		lanIP:       lanIP,
		tailscaleIP: tailscaleIP,
		cache:       make(map[string]cachedCert),
	}
}

// TLSConfig returns a hardened *tls.Config wired to Manager.GetCertificate.
func (m *Manager) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: m.GetCertificate,
		NextProtos:     []string{"h2", "http/1.1"},
	}
}

// GetCertificate implements tls.Config.GetCertificate, minting an on-the-fly
// leaf certificate for any authorized local domain, .local host, or local IP.
func (m *Manager) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	host := ""
	if hello != nil {
		host = strings.Trim(strings.ToLower(strings.TrimSpace(hello.ServerName)), ".")
	}
	if host == "" {
		if m.lanIP != nil {
			host = m.lanIP.String()
		} else {
			host = "localhost"
		}
	}

	if !m.isAuthorizedHost(host) {
		return nil, fmt.Errorf("tls: refusing to mint certificate for unauthorized host %q", host)
	}

	now := time.Now()
	m.mu.RLock()
	if entry, ok := m.cache[host]; ok && entry.notAfter.Sub(now) > leafRenewThreshold {
		m.mu.RUnlock()
		return entry.tlsCert, nil
	}
	m.mu.RUnlock()

	cert, notAfter, err := m.mintLeaf(host)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	if len(m.cache) >= maxCachedLeafCerts {
		// Simple bounded eviction to prevent unbounded memory growth.
		m.cache = make(map[string]cachedCert)
	}
	m.cache[host] = cachedCert{tlsCert: cert, notAfter: notAfter}
	m.mu.Unlock()

	return cert, nil
}

// isAuthorizedHost ensures Callsign only signs leaf certificates for its own
// local hub, IPs, .local names, and configured custom extensions.
func (m *Manager) isAuthorizedHost(host string) bool {
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	if m.lanIP != nil && host == m.lanIP.String() {
		return true
	}
	if m.tailscaleIP != nil && host == m.tailscaleIP.String() {
		return true
	}
	if m.store == nil {
		return false
	}
	for _, d := range m.store.Domains() {
		if host == d || host == d+".local" || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	if _, ok := m.store.ResolveHost(host); ok {
		return true
	}
	return false
}

func (m *Manager) mintLeaf(host string) (*tls.Certificate, time.Time, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("generate leaf key for %s: %w", host, err)
	}

	serial, err := randomSerial()
	if err != nil {
		return nil, time.Time{}, err
	}

	pubBytes, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("marshal leaf public key: %w", err)
	}
	ski := sha256.Sum256(pubBytes)

	now := time.Now()
	notAfter := now.AddDate(0, 0, leafValidDays)

	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   host,
			Organization: []string{"Callsign Local HTTPS"},
		},
		NotBefore:             now.Add(-1 * time.Hour),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		SubjectKeyId:          ski[:20],
	}

	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, m.ca.cert, &priv.PublicKey, m.ca.key)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("sign leaf certificate for %s: %w", host, err)
	}

	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("parse leaf certificate for %s: %w", host, err)
	}

	tlsCert := &tls.Certificate{
		Certificate: [][]byte{der, m.ca.certDER},
		PrivateKey:  priv,
		Leaf:        leaf,
	}
	return tlsCert, notAfter, nil
}
