package dnsserver

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"

	"github.com/cofys/callsign/internal/tld"
)

// Peer is a sibling Callsign daemon on the LAN that owns a different custom
// domain. Multi-daemon households run one daemon per box/project; peers let
// any single daemon resolve EVERY daemon's names, so clients (phones,
// laptops) only ever need one daemon's address.
type Peer struct {
	IP         string
	Domain     string // without dots, e.g. "proj"
	InstanceID string // "" for statically configured peers
	DNSPort    int    // 0 means use this daemon's configured DNSPort
}

const (
	peerDiscoveryInterval = 60 * time.Second
	peerProbeTimeout      = 700 * time.Millisecond
	peerMissTimeout       = 500 * time.Millisecond
)

// ComputePeerProof returns an HMAC-SHA256 hex digest binding a daemon's
// identity (instanceID, primary domain, DNS port) to a shared peer secret.
func ComputePeerProof(secret, instanceID, domain string, dnsPort int) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(fmt.Sprintf("%s|%s|%d", instanceID, strings.Trim(strings.ToLower(domain), "."), dnsPort)))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyPeerProof validates a peer's HMAC proof in constant time.
func VerifyPeerProof(secret, instanceID, domain string, dnsPort int, proof string) bool {
	if strings.TrimSpace(secret) == "" || strings.TrimSpace(proof) == "" {
		return false
	}
	expected := ComputePeerProof(secret, instanceID, domain, dnsPort)
	return hmac.Equal([]byte(strings.ToLower(strings.TrimSpace(proof))), []byte(expected))
}

// isValidPeerDomain verifies that an auto-discovered peer's claimed domain is a
// safe private custom suffix (TierGreen) so a rogue host on the LAN cannot
// hijack public ICANN TLDs (.com, .org) or HSTS/reserved suffixes (.dev, .local).
func isValidPeerDomain(domain string) bool {
	clean := strings.Trim(strings.ToLower(strings.TrimSpace(domain)), ".")
	if clean == "" {
		return false
	}
	res := tld.Validate(clean, false)
	return res.Tier == tld.TierGreen && !res.Blocked
}

// peerSnapshot returns the current peer table (discovered + static).
func (s *Server) peerSnapshot() []Peer {
	s.peersMu.RLock()
	defer s.peersMu.RUnlock()
	return append([]Peer{}, s.peers...)
}

func (s *Server) setPeers(peers []Peer) {
	s.peersMu.Lock()
	s.peers = peers
	s.peersMu.Unlock()
}

// peerForZone returns the peer owning qName's zone, if any. qName is a
// lower-case FQDN with a trailing dot ("plex.proj.").
func (s *Server) peerForZone(qName string) (Peer, bool) {
	for _, p := range s.peerSnapshot() {
		fqdn := p.Domain + "."
		if qName == fqdn || strings.HasSuffix(qName, "."+fqdn) {
			return p, true
		}
	}
	return Peer{}, false
}

func (s *Server) isPeerIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	for _, p := range s.peerSnapshot() {
		if peerIP := net.ParseIP(p.IP); peerIP != nil && peerIP.Equal(ip) {
			return true
		}
	}
	return false
}

// exchangePeer sends r to the peer's DNS port and returns its response.
func (s *Server) exchangePeer(r *dns.Msg, peer Peer, client *dns.Client) (*dns.Msg, error) {
	port := peer.DNSPort
	if port <= 0 {
		port = s.store.DNSPort()
	}
	target := net.JoinHostPort(peer.IP, fmt.Sprintf("%d", port))
	resp, _, err := client.Exchange(r, target)
	if err == nil && resp != nil && resp.Truncated {
		resp, _, err = s.dnsClientTC.Exchange(r, target)
	}
	return resp, err
}

// forwardToPeer relays the query to the zone's owner and writes its answer.
// Returns false when the peer can't be reached (caller falls back).
func (s *Server) forwardToPeer(w dns.ResponseWriter, r *dns.Msg, peer Peer) bool {
	resp, err := s.exchangePeer(r, peer, s.dnsClient)
	if err != nil || resp == nil {
		return false
	}
	_ = w.WriteMsg(resp)
	return true
}

// tryPeersForLocalMiss offers an unknown `.local` query to each peer in
// turn and returns the first non-NXDOMAIN answer, or nil.
func (s *Server) tryPeersForLocalMiss(r *dns.Msg) *dns.Msg {
	for _, peer := range s.peerSnapshot() {
		resp, err := s.exchangePeer(r, peer, s.peerClient)
		if err != nil || resp == nil {
			continue
		}
		if resp.Rcode != dns.RcodeNameError {
			return resp
		}
	}
	return nil
}

// discoverPeersLoop keeps the peer table fresh: static config plus a /24
// identity scan (unless --no-peer-discovery is set), refreshed every minute.
func (s *Server) discoverPeersLoop(ctx context.Context) {
	s.refreshPeers()
	ticker := time.NewTicker(peerDiscoveryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.refreshPeers()
		}
	}
}

func (s *Server) refreshPeers() {
	ownDomains := make(map[string]bool)
	for _, d := range s.store.Domains() {
		ownDomains[d] = true
	}

	merged := []Peer{}
	seen := map[string]bool{} // by IP

	add := func(p Peer) {
		if p.IP == "" || p.Domain == "" || ownDomains[p.Domain] {
			return
		}
		if seen[p.IP] {
			return
		}
		seen[p.IP] = true
		merged = append(merged, p)
	}

	for _, p := range s.store.Peers() {
		add(Peer{IP: p.IP, Domain: p.Domain})
	}
	if !s.store.NoPeerDiscovery() {
		for _, p := range s.scanForPeers() {
			add(p)
		}
	}
	s.setPeers(merged)
}

type identityResponse struct {
	InstanceID string `json:"instanceId"`
	Domain     string `json:"domain"`
	DNSPort    int    `json:"dnsPort"`
	PeerProof  string `json:"peerProof,omitempty"`
}

// scanForPeers probes every host on the daemon's LAN /24 for
// GET /api/identity — the same discovery the companion app performs.
func (s *Server) scanForPeers() []Peer {
	lanIP := s.lanIP
	if lanIP == nil || !lanIP.IsPrivate() {
		return nil
	}
	prefix := lanIP.String()
	prefix = prefix[:strings.LastIndex(prefix, ".")+1]
	peerSecret := s.store.PeerSecret()

	httpClient := &http.Client{Timeout: peerProbeTimeout}
	found := []Peer{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 32)

	for host := 1; host <= 254; host++ {
		ip := fmt.Sprintf("%s%d", prefix, host)
		if ip == lanIP.String() {
			continue
		}
		wg.Add(1)
		go func(ip string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			url := fmt.Sprintf("http://%s/api/identity", ip)
			if port := s.store.HTTPPort(); port != 80 {
				url = fmt.Sprintf("http://%s:%d/api/identity", ip, port)
			}
			resp, err := httpClient.Get(url)
			if err != nil || resp.StatusCode != http.StatusOK {
				if resp != nil {
					resp.Body.Close()
				}
				return
			}
			body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if err != nil {
				return
			}
			var ident identityResponse
			if json.Unmarshal(body, &ident) != nil {
				return
			}
			dom := strings.Trim(strings.ToLower(strings.TrimSpace(ident.Domain)), ".")
			id := strings.TrimSpace(ident.InstanceID)
			if dom == "" || id == "" || id == s.store.InstanceID() {
				return
			}
			if !strings.HasPrefix(id, "cs-") && !strings.HasPrefix(id, "ln-") {
				return
			}
			if !isValidPeerDomain(dom) {
				return
			}
			if peerSecret != "" && !VerifyPeerProof(peerSecret, id, dom, ident.DNSPort, ident.PeerProof) {
				return
			}
			mu.Lock()
			found = append(found, Peer{
				IP:         ip,
				Domain:     dom,
				InstanceID: id,
				DNSPort:    ident.DNSPort,
			})
			mu.Unlock()
		}(ip)
	}
	wg.Wait()
	return found
}
