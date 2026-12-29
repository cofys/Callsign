package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/cofys/callsign/internal/config"
	"github.com/cofys/callsign/internal/dashboard"
	"github.com/cofys/callsign/internal/dnsserver"
	"github.com/cofys/callsign/internal/hosts"
	"github.com/cofys/callsign/internal/localtls"
	"github.com/cofys/callsign/internal/mcp"
	"github.com/cofys/callsign/internal/mdns"
	"github.com/cofys/callsign/internal/netutil"
	"github.com/cofys/callsign/internal/proxy"
	"github.com/cofys/callsign/internal/service"
	"github.com/cofys/callsign/internal/tld"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	subcmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch subcmd {
	case "setup":
		err = runSetup(args)
	case "serve":
		err = runServe(args)
	case "add":
		err = runAdd(args)
	case "rm", "remove":
		err = runRemove(args)
	case "ls", "list", "status":
		err = runList(args)
	case "trust":
		err = runTrust(args)
	case "service":
		err = runService(args)
	case "doctor":
		err = runDoctor(args)
	case "mcp":
		err = runMCP(args)
	case "-h", "--help", "help":
		printUsage()
		return
	default:
		if strings.Contains(subcmd, "=") {
			err = runServe(os.Args[1:])
		} else {
			fmt.Fprintf(os.Stderr, "Unknown command %q\n\n", subcmd)
			printUsage()
			os.Exit(1)
		}
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`Callsign — Create Any Custom Local Domain Extension on Your Network (HTTP + Local HTTPS)

Usage:
  callsign setup [--domain x] [--config callsign.yaml] [--yes]
  callsign serve [name=target...] [--domain x[,home,john]] [--http-port 80] [--https-port 443] [--no-https] [--ca-dir <dir>] [--dns-port 53] [--config callsign.yaml] [--no-dns] [--no-hosts] [--allow-lan-mutations] [--admin-token <token>] [--no-peer-discovery] [--peer-secret <secret>] [--allow-agent-mutations] [--agent-token <token>]
  callsign add <name[.ext]=target> [--config callsign.yaml] [--force]
  callsign rm <name[.ext]> [--config callsign.yaml]
  callsign ls [--config callsign.yaml] [--json]
  callsign trust [--ca-dir <dir>] [--uninstall] [--status]
  callsign service <install|uninstall|status|print> [--domain x] [--config callsign.yaml]
  callsign mcp [--config callsign.yaml] [--allow-agent-mutations] [--agent-token <token>]
  callsign doctor [--domain x] [--ca-dir <dir>]

Examples:
  sudo callsign setup
  callsign serve plex=32400 ha=8123 api.john=8000 --domain x
  callsign add jellyfin=8096
  callsign add blog.devbox=3000
  callsign doctor --domain x`)
}

// runSetup implements `callsign setup` — one-command guided setup that configures
// your domain, trusts the Local Root CA, installs the OS background service, and
// prints the exact phone/Tailscale onboarding links.
func runSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	domainFlag := fs.String("domain", "", "Primary custom local domain extension (default: x)")
	configPath := fs.String("config", config.DefaultConfigPath, "Path to callsign.yaml")
	caDir := fs.String("ca-dir", "", "Directory for Callsign's local Root CA")
	yes := fs.Bool("yes", false, "Accept defaults without interactive prompts")
	if err := fs.Parse(args); err != nil {
		return err
	}

	fmt.Println("╭──────────────────────────────────────────────────────────────╮")
	fmt.Println("│  Callsign One-Command Setup                                  │")
	fmt.Println("╰──────────────────────────────────────────────────────────────╯")

	reader := bufio.NewReader(os.Stdin)
	chosenDomain := strings.TrimSpace(*domainFlag)
	if chosenDomain == "" {
		if *yes {
			chosenDomain = config.DefaultDomain
		} else {
			fmt.Printf("1. Primary custom extension [default: %s]: ", config.DefaultDomain)
			line, _ := reader.ReadString('\n')
			chosenDomain = strings.TrimSpace(line)
			if chosenDomain == "" {
				chosenDomain = config.DefaultDomain
			}
		}
	}

	chosenDomain = config.NormalizeDomain(chosenDomain)
	tldRes := tld.Validate(chosenDomain, false)
	if tldRes.Tier == tld.TierRed && tldRes.Blocked {
		return fmt.Errorf("[TLD SAFETY BLOCK] %s: %s", tldRes.Title, tldRes.Message)
	}
	if tldRes.Tier == tld.TierYellow {
		fmt.Printf("   ⚠️  %s: %s\n", tldRes.Title, tldRes.Message)
	}

	// Save baseline config
	store := config.NewStore(*configPath)
	if err := store.Load(); err != nil {
		return err
	}
	store.SetRuntimeFlags(chosenDomain, 0, 0, false, false)
	if *caDir != "" {
		store.SetHTTPSFlags(0, false, *caDir)
	}
	if err := store.Save(); err != nil {
		return fmt.Errorf("save %s: %w", store.Path(), err)
	}
	fmt.Printf("✓ Saved configuration to %s (extension: .%s)\n", store.Path(), store.Domain())

	// Trust Local Root CA
	ca, err := localtls.LoadOrCreate(*caDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "⚠️  Could not create Local Root CA: %v\n", err)
	} else {
		if target, err := localtls.Trust(ca); err != nil {
			fmt.Fprintf(os.Stderr, "⚠️  Could not install Root CA automatically: %v\n   (Run `sudo callsign trust` later for green-lock HTTPS)\n", err)
		} else {
			fmt.Printf("✓ Trusted Local Root CA in %s\n", target)
		}
	}

	// Install & start OS background service
	resolvedUser := ""
	if sudoUser := strings.TrimSpace(os.Getenv("SUDO_USER")); sudoUser != "" {
		resolvedUser = sudoUser
	} else if cur, err := user.Current(); err == nil {
		resolvedUser = cur.Username
	}
	exe, _ := os.Executable()
	wd, _ := os.Getwd()
	spec := service.Spec{
		BinaryPath: exe,
		ConfigPath: *configPath,
		WorkDir:    wd,
		Domain:     chosenDomain,
		User:       resolvedUser,
	}
	if err := service.Install(spec); err != nil {
		fmt.Fprintf(os.Stderr, "⚠️  Could not install background service: %v\n   (You can still run `callsign serve --domain %s` manually)\n", err, chosenDomain)
	} else {
		fmt.Println("✓ Installed and started Callsign background service.")
	}

	lanIP, _, err := netutil.PrimaryLANIPv4()
	ipStr := "127.0.0.1"
	if err == nil && lanIP != nil {
		ipStr = lanIP.String()
	}
	tsIP, _ := netutil.TailscaleIPv4()

	fmt.Println("\nAll set! Next steps:")
	fmt.Printf("  • Add your first app  : callsign add plex=32400  (or callsign add api.john=8000)\n")
	fmt.Printf("  • Open on this device : https://%s.local\n", chosenDomain)
	fmt.Printf("  • Connect phones      : Open http://%s/setup on your iPhone or Android\n", ipStr)
	if tsIP != nil {
		fmt.Printf("  • Tailscale Zero-App  : In Tailscale Admin → DNS → Add custom nameserver %s (Restrict to domain: %s)\n", tsIP.String(), chosenDomain)
	}
	return nil
}

// runServe implements `callsign serve [name=target...] [flags]`.
func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	domainFlag := fs.String("domain", "", "Custom local domain suffix or comma-separated list (e.g. x or x,home,john)")
	httpPortFlag := fs.Int("http-port", 0, "HTTP & WebSocket reverse proxy port (default 80)")
	httpsPortFlag := fs.Int("https-port", 0, "Local HTTPS (Auto-CA) reverse proxy port (default 443)")
	noHTTPS := fs.Bool("no-https", false, "Disable built-in local HTTPS (Auto-CA) listener")
	caDirFlag := fs.String("ca-dir", "", "Directory to store/load Callsign's local Root CA")
	dnsPortFlag := fs.Int("dns-port", 0, "Authoritative DNS + Forwarder port (default 53)")
	configPath := fs.String("config", config.DefaultConfigPath, "Path to callsign.yaml")
	noDNS := fs.Bool("no-dns", false, "Disable unicast DNS server on port 53")
	noHosts := fs.Bool("no-hosts", false, "Disable /etc/hosts synchronization")
	allowLANMutations := fs.Bool("allow-lan-mutations", false, "Allow non-loopback LAN clients to add/remove services from the web hub without a token")
	adminToken := fs.String("admin-token", "", "Token required for non-loopback LAN web hub mutations (X-Callsign-Token or Bearer)")
	noPeerDiscovery := fs.Bool("no-peer-discovery", false, "Disable automatic LAN /24 sibling daemon discovery")
	peerSecret := fs.String("peer-secret", "", "Shared HMAC secret required to authenticate sibling Callsign daemons")
	forceTLD := fs.Bool("force", false, "Override Red HSTS-preloaded TLD block")
	allowMutations := fs.Bool("allow-agent-mutations", false, "Allow AI agents to register or remove services")
	agentToken := fs.String("agent-token", "", "Bearer token required for mutating agent tool calls over /mcp")

	var pairs []string
	var flagArgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flagArgs = append(flagArgs, a)
			if (a == "--domain" || a == "-domain" ||
				a == "--http-port" || a == "-http-port" ||
				a == "--https-port" || a == "-https-port" ||
				a == "--ca-dir" || a == "-ca-dir" ||
				a == "--dns-port" || a == "-dns-port" ||
				a == "--config" || a == "-config" ||
				a == "--admin-token" || a == "-admin-token" ||
				a == "--peer-secret" || a == "-peer-secret" ||
				a == "--agent-token" || a == "-agent-token") && i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
		} else {
			pairs = append(pairs, a)
		}
	}

	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	pairs = append(pairs, fs.Args()...)

	store := config.NewStore(*configPath)
	if err := store.Load(); err != nil {
		return err
	}

	store.SetRuntimeFlags(*domainFlag, *httpPortFlag, *dnsPortFlag, *noDNS, *noHosts)
	store.SetHTTPSFlags(*httpsPortFlag, *noHTTPS, *caDirFlag)
	store.SetSecurityFlags(*allowLANMutations, *adminToken, *noPeerDiscovery, *peerSecret)

	for _, expr := range pairs {
		svc, err := config.ParseServicePair(expr)
		if err != nil {
			return err
		}
		store.Upsert(svc)
	}

	for _, dom := range store.Domains() {
		tldRes := tld.Validate(dom, *forceTLD)
		if tldRes.Tier == tld.TierRed {
			if tldRes.Blocked {
				return fmt.Errorf("[TLD SAFETY BLOCK] %s: %s", tldRes.Title, tldRes.Message)
			}
			fmt.Fprintf(os.Stderr, "⚠️  [TLD WARNING - FORCED] %s: %s\n", tldRes.Title, tldRes.Message)
		} else if tldRes.Tier == tld.TierYellow {
			fmt.Fprintf(os.Stderr, "⚠️  [%s] %s\n", tldRes.Title, tldRes.Message)
		}
	}

	if err := store.Save(); err != nil {
		fmt.Fprintf(os.Stderr, "⚠️  Could not save %s: %v\n", store.Path(), err)
	}

	lanIP, ifaceName, err := netutil.PrimaryLANIPv4()
	if err != nil {
		lanIP = net.ParseIP("127.0.0.1")
		ifaceName = "loopback"
		fmt.Fprintf(os.Stderr, "⚠️  Could not detect LAN IPv4 (%v); falling back to 127.0.0.1\n", err)
	}

	if isolated, reason := netutil.ContainerNotice(); isolated {
		fmt.Fprintf(os.Stderr, "⚠️  [CONTAINER NOTICE] %s\n", reason)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	hostsMgr := hosts.NewManager()

	buildMDNSHostnames := func() []string {
		primary := store.Domain()
		domains := store.Domains()
		svcs := store.List()
		names := make([]string, 0, len(domains)+len(svcs))
		hostEntries := make([]string, 0, len(domains)+len(svcs))

		for _, d := range domains {
			names = append(names, d+".local")
			hostEntries = append(hostEntries, d)
		}
		for _, s := range svcs {
			names = append(names, s.LocalFQDN())
			hostEntries = append(hostEntries, s.FQDN(primary))
		}
		if !store.NoHosts() {
			if err := hostsMgr.SyncHostnames(lanIP, hostEntries); err != nil {
				// Non-fatal if run without root privileges
			}
		}
		return names
	}

	mdnsResponder, mdnsErr := mdns.NewResponder(lanIP, buildMDNSHostnames())
	if mdnsErr != nil {
		fmt.Fprintf(os.Stderr, "⚠️  mDNS responder (UDP 5353) unavailable: %v\n", mdnsErr)
	} else {
		go mdnsResponder.Start(ctx)
		defer mdnsResponder.Close()
	}

	store.OnChange(func() {
		names := buildMDNSHostnames()
		if mdnsResponder != nil {
			mdnsResponder.SetHostnames(names)
		}
	})

	var dnsBound []string
	var dnsSrv *dnsserver.Server
	if !store.NoDNS() {
		dnsSrv = dnsserver.New(store, lanIP)
		bound, err := dnsSrv.Start(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "⚠️  DNS server (port %d) not bound: %v (mDNS .local still works!)\n", store.DNSPort(), err)
		} else {
			dnsBound = bound
			defer dnsSrv.Close()
		}
	}

	tsIP, _ := netutil.TailscaleIPv4()
	mcpSrv := mcp.NewServer(store, lanIP, tsIP, *allowMutations, *agentToken)

	dashHandler := dashboard.NewHandler(store, lanIP)
	dashHandler.SetTailscaleIP(tsIP)
	dashHandler.SetMCPHandler(mcpSrv)
	defer dashHandler.Close()

	proxyRouter := proxy.NewRouter(store, lanIP, dashHandler)
	proxyRouter.SetTailscaleIP(tsIP)

	var ca *localtls.CA
	var httpsServer *http.Server
	httpsActive := false
	if !store.NoHTTPS() {
		loadedCA, caErr := localtls.LoadOrCreate(store.CADir())
		if caErr != nil {
			fmt.Fprintf(os.Stderr, "⚠️  Local HTTPS Auto-CA unavailable: %v (continuing in HTTP-only mode)\n", caErr)
		} else {
			ca = loadedCA
			tlsMgr := localtls.NewManager(ca, store, lanIP, tsIP)
			httpsAddr := fmt.Sprintf("0.0.0.0:%d", store.HTTPSPort())
			rawHTTPSLn, lnErr := net.Listen("tcp4", httpsAddr)
			if lnErr != nil {
				fmt.Fprintf(os.Stderr, "⚠️  HTTPS proxy (%s) not bound: %v (continuing in HTTP-only mode; pass --https-port 8443 or --no-https)\n", httpsAddr, lnErr)
				dashHandler.SetCA(ca.CertDER(), ca.CertPEM(), false)
			} else {
				httpsActive = true
				dashHandler.SetCA(ca.CertDER(), ca.CertPEM(), true)
				tlsLn := tls.NewListener(rawHTTPSLn, tlsMgr.TLSConfig())
				httpsServer = &http.Server{
					Handler:           proxyRouter,
					ReadHeaderTimeout: 10 * time.Second,
				}
				go func() {
					if err := httpsServer.Serve(tlsLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
						fmt.Fprintf(os.Stderr, "⚠️  HTTPS server error: %v\n", err)
					}
				}()
			}
		}
	}

	httpAddr := fmt.Sprintf("0.0.0.0:%d", store.HTTPPort())
	httpLn, err := net.Listen("tcp4", httpAddr)
	if err != nil {
		return fmt.Errorf("bind HTTP proxy on %s: %w (on Linux, run: sudo setcap 'cap_net_bind_service=+ep' $(which callsign) or pass --http-port 8080)", httpAddr, err)
	}

	httpServer := &http.Server{
		Handler:           proxyRouter,
		ReadHeaderTimeout: 10 * time.Second,
	}

	adminServer := startAdminServer(dashHandler)
	defer func() {
		if adminServer != nil {
			_ = adminServer.Close()
		}
	}()

	printStartupBanner(store, lanIP, ifaceName, mdnsErr == nil, dnsBound, httpsActive, ca)

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
		if httpsServer != nil {
			_ = httpsServer.Shutdown(shutdownCtx)
		}
	}()

	if err := httpServer.Serve(httpLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}

	if !store.NoHosts() {
		_ = hostsMgr.Cleanup()
	}
	fmt.Println("\nCallsign stopped cleanly.")
	return nil
}

func startAdminServer(dashHandler *dashboard.Handler) *http.Server {
	ln, err := net.Listen("tcp4", config.DefaultAdminAddr)
	if err != nil {
		return nil
	}
	srv := &http.Server{
		Handler:           dashHandler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	return srv
}

func printStartupBanner(store *config.Store, lanIP net.IP, iface string, mdnsActive bool, dnsBound []string, httpsActive bool, ca *localtls.CA) {
	domain := store.Domain()
	domains := store.Domains()
	portSuffix := ""
	if store.HTTPPort() != 80 {
		portSuffix = fmt.Sprintf(":%d", store.HTTPPort())
	}
	httpsPortSuffix := ""
	if store.HTTPSPort() != 443 {
		httpsPortSuffix = fmt.Sprintf(":%d", store.HTTPSPort())
	}

	extLabels := make([]string, 0, len(domains))
	for _, d := range domains {
		extLabels = append(extLabels, "*."+d)
	}

	mutPolicy := "Localhost only (read-only on LAN)"
	if store.AdminToken() != "" {
		mutPolicy = "Token-protected on LAN (--admin-token)"
	} else if store.AllowLANMutations() {
		mutPolicy = "Open on LAN (--allow-lan-mutations)"
	}

	fmt.Println("╭──────────────────────────────────────────────────────────────────────────╮")
	fmt.Printf("│  Callsign daemon online · LAN IP: %-15s (%s)%*s│\n", lanIP.String(), iface, maxInt(0, 20-len(iface)), "")
	fmt.Println("╰──────────────────────────────────────────────────────────────────────────╯")
	fmt.Printf("  Dashboard Hub   : http://%s.local%s  |  http://%s%s\n", domain, portSuffix, domain, portSuffix)
	fmt.Printf("  Phone / Devices : http://%s%s/setup (auto-detects iOS, Android, Windows, Mac)\n", lanIP.String(), portSuffix)
	fmt.Printf("  Web Mutations   : %s\n", mutPolicy)
	if httpsActive {
		fmt.Printf("  Local HTTPS     : TCP %d (Auto-CA active · run `sudo callsign trust` once)\n", store.HTTPSPort())
	}
	if ca != nil {
		fmt.Printf("  Root CA Cert    : %s (http://%s.local%s/setup/ca.crt)\n", ca.CertPath(), domain, portSuffix)
	}
	if mdnsActive {
		fmt.Printf("  mDNS Responder  : UDP 224.0.0.251:5353 (A + immediate AAAA NODATA)\n")
	}
	if len(dnsBound) > 0 {
		fmt.Printf("  Local DNS       : %s (%s + DoH Canary NXDOMAIN)\n", strings.Join(dnsBound, ", "), strings.Join(extLabels, ", "))
	}
	fmt.Println()

	scheme := "http"
	displayPort := portSuffix
	if httpsActive {
		scheme = "https"
		displayPort = httpsPortSuffix
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(tw, "  SERVICE\tINSTANT mDNS (.local)\tCUSTOM DOMAIN\tUPSTREAM TARGET")
	fmt.Fprintln(tw, "  ───────\t─────────────────────\t─────────────\t───────────────")
	for _, s := range store.List() {
		fmt.Fprintf(
			tw,
			"  %s\t%s://%s%s\t%s://%s%s\t%s\n",
			s.Name,
			scheme,
			s.LocalFQDN(),
			displayPort,
			scheme,
			s.FQDN(domain),
			displayPort,
			s.TargetURL,
		)
	}
	_ = tw.Flush()
	fmt.Println("\nPress Ctrl+C to stop and clean up.")
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// runTrust implements `callsign trust [--ca-dir <dir>] [--uninstall] [--status]`.
func runTrust(args []string) error {
	fs := flag.NewFlagSet("trust", flag.ContinueOnError)
	caDir := fs.String("ca-dir", "", "Directory containing Callsign's local Root CA")
	uninstall := fs.Bool("uninstall", false, "Remove Callsign's local Root CA from the OS trust store")
	statusOnly := fs.Bool("status", false, "Display local Root CA path and SHA-256 fingerprint")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ca, err := localtls.LoadOrCreate(*caDir)
	if err != nil {
		return err
	}

	if *statusOnly {
		fmt.Printf("Callsign Local Root CA\n")
		fmt.Printf("  Certificate : %s\n", ca.CertPath())
		fmt.Printf("  Subject     : %s\n", ca.Certificate().Subject.CommonName)
		fmt.Printf("  Expires     : %s\n", ca.Certificate().NotAfter.Format(time.RFC3339))
		fmt.Printf("  SHA-256     : %s\n", ca.FingerprintSHA256())
		return nil
	}

	if *uninstall {
		target, err := localtls.Untrust(ca)
		if err != nil {
			return err
		}
		fmt.Printf("✓ Removed Callsign Local Root CA from %s.\n", target)
		return nil
	}

	target, err := localtls.Trust(ca)
	if err != nil {
		return err
	}
	fmt.Printf("✓ Installed Callsign Local Root CA into %s.\n", target)
	fmt.Printf("  Certificate : %s\n", ca.CertPath())
	fmt.Printf("  SHA-256     : %s\n", ca.FingerprintSHA256())
	fmt.Println("  Restart your browser if it is already open so https://<app>.<ext> shows a green lock.")
	return nil
}

// runAdd implements `callsign add <name[.ext]=target>`.
func runAdd(args []string) error {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	configPath := fs.String("config", config.DefaultConfigPath, "Path to callsign.yaml")
	forceTLD := fs.Bool("force", false, "Override Red HSTS-preloaded TLD block")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: callsign add <name[.ext]=target>")
	}

	svc, err := config.ParseServicePair(fs.Arg(0))
	if err != nil {
		return err
	}

	if svc.Domain != "" {
		res := tld.Validate(svc.Domain, *forceTLD)
		if res.Tier == tld.TierRed && res.Blocked {
			return fmt.Errorf("[TLD SAFETY BLOCK] %s: %s", res.Title, res.Message)
		}
		if res.Tier != tld.TierGreen {
			fmt.Fprintf(os.Stderr, "⚠️  [%s] %s\n", res.Title, res.Message)
		}
	}

	payload, _ := json.Marshal(map[string]string{
		"name":   svc.Name,
		"target": svc.TargetURL,
	})
	resp, err := http.Post("http://"+config.DefaultAdminAddr+"/api/services", "application/json", bytes.NewReader(payload))
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if svc.Domain != "" {
				fmt.Printf("✓ Added and hot-reloaded %s -> %s (https://%s & https://%s)\n", svc.Name, svc.TargetURL, svc.FQDN(svc.Domain), svc.LocalFQDN())
			} else {
				fmt.Printf("✓ Added and hot-reloaded %s -> %s (https://%s)\n", svc.Name, svc.TargetURL, svc.LocalFQDN())
			}
			return nil
		}
	}

	store := config.NewStore(*configPath)
	if err := store.Load(); err != nil {
		return err
	}
	store.Upsert(svc)
	if err := store.Save(); err != nil {
		return err
	}
	fmt.Printf("✓ Saved %s -> %s to %s (daemon not running; start with `callsign serve`)\n", svc.Name, svc.TargetURL, store.Path())
	return nil
}

// runRemove implements `callsign rm <name[.ext]>`.
func runRemove(args []string) error {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	configPath := fs.String("config", config.DefaultConfigPath, "Path to callsign.yaml")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: callsign rm <name[.ext]>")
	}
	name := strings.ToLower(strings.TrimSpace(fs.Arg(0)))

	req, _ := http.NewRequest(http.MethodDelete, "http://"+config.DefaultAdminAddr+"/api/services/"+name, nil)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			fmt.Printf("✓ Removed %q from running daemon and config.\n", name)
			return nil
		}
	}

	store := config.NewStore(*configPath)
	if err := store.Load(); err != nil {
		return err
	}
	if !store.Remove(name) {
		return fmt.Errorf("service %q not found in %s", name, store.Path())
	}
	if err := store.Save(); err != nil {
		return err
	}
	fmt.Printf("✓ Removed %q from %s.\n", name, store.Path())
	return nil
}

// runList implements `callsign ls [--json]`.
func runList(args []string) error {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	configPath := fs.String("config", config.DefaultConfigPath, "Path to callsign.yaml")
	asJSON := fs.Bool("json", false, "Output machine-readable JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}

	client := &http.Client{Timeout: 800 * time.Millisecond}
	if resp, err := client.Get("http://" + config.DefaultAdminAddr + "/api/status"); err == nil {
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if *asJSON {
			fmt.Println(strings.TrimSpace(string(body)))
			return nil
		}
		var data struct {
			Domain   string                    `json:"domain"`
			Domains  []string                  `json:"domains"`
			LanIP    string                    `json:"lanIp"`
			Services []dashboard.ServiceStatus `json:"services"`
		}
		if json.Unmarshal(body, &data) == nil {
			doms := data.Domains
			if len(doms) == 0 && data.Domain != "" {
				doms = []string{data.Domain}
			}
			printServiceStatusTable(doms, data.LanIP, data.Services, true)
			return nil
		}
	}

	store := config.NewStore(*configPath)
	if err := store.Load(); err != nil {
		return err
	}
	lanIP, _, err := netutil.PrimaryLANIPv4()
	ipStr := "127.0.0.1"
	if err == nil && lanIP != nil {
		ipStr = lanIP.String()
	}

	var rows []dashboard.ServiceStatus
	for _, s := range store.List() {
		probe := netutil.ProbeTCP(s.HostPort, 400*time.Millisecond)
		rows = append(rows, dashboard.ServiceStatus{
			Name:      s.Name,
			Target:    s.TargetURL,
			HostPort:  s.HostPort,
			LocalURL:  fmt.Sprintf("http://%s", s.LocalFQDN()),
			DomainURL: fmt.Sprintf("http://%s", s.FQDN(store.Domain())),
			Online:    probe.Online,
			LatencyMs: probe.LatencyMs,
		})
	}
	if *asJSON {
		out, _ := json.MarshalIndent(map[string]any{
			"running":  false,
			"domain":   store.Domain(),
			"domains":  store.Domains(),
			"lanIp":    ipStr,
			"services": rows,
		}, "", "  ")
		fmt.Println(string(out))
		return nil
	}
	printServiceStatusTable(store.Domains(), ipStr, rows, false)
	return nil
}

func printServiceStatusTable(domains []string, lanIP string, services []dashboard.ServiceStatus, daemonLive bool) {
	stateLabel := "stopped (reading config)"
	if daemonLive {
		stateLabel = "running"
	}
	dotted := make([]string, 0, len(domains))
	for _, d := range domains {
		dotted = append(dotted, "."+d)
	}
	fmt.Printf("Callsign (%s) · LAN IP: %s · Extensions: %s\n\n", stateLabel, lanIP, strings.Join(dotted, ", "))
	if len(services) == 0 {
		fmt.Println("No services configured. Add one with: callsign add plex=32400")
		return
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(tw, "NAME\t.LOCAL URL\tCUSTOM URL\tUPSTREAM\tSTATUS")
	fmt.Fprintln(tw, "────\t──────────\t──────────\t────────\t──────")
	for _, s := range services {
		status := "OFFLINE"
		if s.Online {
			status = fmt.Sprintf("ONLINE (%dms)", s.LatencyMs)
		}
		localURL := s.LocalURL
		if s.HTTPSLocalURL != "" {
			localURL = s.HTTPSLocalURL
		}
		domainURL := s.DomainURL
		if s.HTTPSDomainURL != "" {
			domainURL = s.HTTPSDomainURL
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.Name, localURL, domainURL, s.Target, status)
	}
	_ = tw.Flush()
}

// runService implements `callsign service <install|uninstall|status|print>`.
func runService(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: callsign service <install|uninstall|status|print> [--domain x] [--config callsign.yaml]")
	}
	action := args[0]
	fs := flag.NewFlagSet("service", flag.ContinueOnError)
	domain := fs.String("domain", config.DefaultDomain, "Custom domain suffix or comma-separated list")
	configPath := fs.String("config", config.DefaultConfigPath, "Path to callsign.yaml")
	svcUser := fs.String("user", "", "Linux user for systemd service (defaults to SUDO_USER or current user)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	resolvedUser := strings.TrimSpace(*svcUser)
	if resolvedUser == "" {
		if sudoUser := strings.TrimSpace(os.Getenv("SUDO_USER")); sudoUser != "" {
			resolvedUser = sudoUser
		} else if cur, err := user.Current(); err == nil {
			resolvedUser = cur.Username
		}
	}

	exe, _ := os.Executable()
	wd, _ := os.Getwd()
	spec := service.Spec{
		BinaryPath: exe,
		ConfigPath: *configPath,
		WorkDir:    wd,
		Domain:     *domain,
		User:       resolvedUser,
	}

	switch action {
	case "install":
		if err := service.Install(spec); err != nil {
			return err
		}
		fmt.Println("✓ Callsign background service installed and started.")
		return nil
	case "uninstall", "remove":
		if err := service.Uninstall(); err != nil {
			return err
		}
		fmt.Println("✓ Callsign background service stopped and removed.")
		return nil
	case "status":
		st, err := service.Status()
		if err != nil {
			return err
		}
		fmt.Printf("Callsign service status: %s\n", st)
		return nil
	case "print":
		path, content, err := service.RenderForOS(spec)
		if err != nil {
			return err
		}
		fmt.Printf("# Target: %s\n%s", path, content)
		return nil
	default:
		return fmt.Errorf("unknown service action %q (expected install, uninstall, status, or print)", action)
	}
}

// runDoctor implements `callsign doctor`.
func runDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	domain := fs.String("domain", "x", "Domain suffix to validate")
	caDir := fs.String("ca-dir", "", "Directory containing Callsign's local Root CA")
	if err := fs.Parse(args); err != nil {
		return err
	}

	fmt.Println("Callsign network diagnostics")
	fmt.Println("────────────────────────────")

	ip, iface, err := netutil.PrimaryLANIPv4()
	if err != nil {
		fmt.Printf("[FAIL] Primary LAN IPv4 : %v\n", err)
	} else {
		fmt.Printf("[PASS] Primary LAN IPv4 : %s (interface %s)\n", ip.String(), iface)
	}

	if isolated, reason := netutil.ContainerNotice(); isolated {
		fmt.Printf("[WARN] Network Isolation: %s\n", reason)
	} else {
		fmt.Println("[PASS] Network Mode     : Host L2 multicast reachable")
	}

	ifaces, err := netutil.MulticastInterfaces()
	if err != nil || len(ifaces) == 0 {
		fmt.Println("[WARN] mDNS Interfaces  : No active non-loopback multicast interfaces found")
	} else {
		var names []string
		for _, i := range ifaces {
			names = append(names, i.Name)
		}
		fmt.Printf("[PASS] mDNS Interfaces  : %s\n", strings.Join(names, ", "))
	}

	if err := netutil.CheckPortAvailable("tcp4", "0.0.0.0:80"); err != nil {
		fmt.Printf("[WARN] TCP Port 80      : %v (use sudo or setcap cap_net_bind_service=+ep)\n", err)
	} else {
		fmt.Println("[PASS] TCP Port 80      : Available for HTTP/WebSocket Reverse Proxy")
	}

	if err := netutil.CheckPortAvailable("tcp4", "0.0.0.0:443"); err != nil {
		fmt.Printf("[WARN] TCP Port 443     : %v (use sudo, setcap, or --https-port 8443)\n", err)
	} else {
		fmt.Println("[PASS] TCP Port 443     : Available for Local HTTPS (Auto-CA)")
	}

	bindDNSAddr := "0.0.0.0:53"
	if ip != nil {
		bindDNSAddr = fmt.Sprintf("%s:53", ip.String())
	}
	if err := netutil.CheckPortAvailable("udp4", bindDNSAddr); err != nil {
		fmt.Printf("[WARN] UDP Port 53      : %v (bound on %s)\n", err, bindDNSAddr)
	} else {
		fmt.Printf("[PASS] UDP Port 53      : Available on %s\n", bindDNSAddr)
	}

	if ca, err := localtls.Load(*caDir); err == nil {
		fmt.Printf("[PASS] Local Root CA    : %s (expires %s)\n", ca.CertPath(), ca.Certificate().NotAfter.Format("2006-01-02"))
	} else {
		fmt.Println("[INFO] Local Root CA    : Not generated yet (created automatically on first `callsign serve` or `callsign trust`)")
	}

	if tsIP, tsIface := netutil.TailscaleIPv4(); tsIP != nil {
		fmt.Printf("[PASS] Tailscale Mesh   : %s (interface %s — Split-Horizon DNS ready)\n", tsIP.String(), tsIface)
	} else {
		fmt.Println("[INFO] Tailscale Mesh   : Not detected (optional — install Tailscale for global *.x access)")
	}

	res := tld.Validate(*domain, false)
	fmt.Printf("[%s] Domain .%-8s : %s — %s\n", res.Tier, res.Domain, res.Title, res.Message)

	return nil
}

// runMCP implements `callsign mcp` (Model Context Protocol JSON-RPC 2.0 server over stdio).
func runMCP(args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	configPath := fs.String("config", config.DefaultConfigPath, "Path to callsign.yaml")
	allowMutations := fs.Bool("allow-agent-mutations", false, "Allow AI agents to register or remove services")
	agentToken := fs.String("agent-token", "", "Optional Bearer token required for mutating agent tool calls")
	if err := fs.Parse(args); err != nil {
		return err
	}

	store := config.NewStore(*configPath)
	if err := store.Load(); err != nil {
		return err
	}

	lanIP, _, err := netutil.PrimaryLANIPv4()
	if err != nil || lanIP == nil {
		lanIP = net.ParseIP("127.0.0.1")
	}
	tsIP, _ := netutil.TailscaleIPv4()

	srv := mcp.NewServer(store, lanIP, tsIP, *allowMutations, *agentToken)
	return srv.ServeStdio(os.Stdin, os.Stdout)
}
