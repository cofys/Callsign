# Callsign

**Create any custom domain extension on your local network — with built-in HTTP & Local HTTPS in one command.**

*Single-binary Go 1.22+ daemon · Open-source Kotlin Android Companion · MIT License*

Callsign replaces `http://192.168.1.50:32400` port bookmarks with clean custom local domains — `https://plex.x`, `https://api.john`, `https://blog.home`, and `https://plex.local` — across every laptop, iPhone, Mac, and Android phone on your Wi-Fi without touching your router.

```bash
# Start serving HTTP (80) + Local HTTPS (443) with your primary extension (.x):
callsign serve plex=32400 ha=8123 --domain x

# Trust Callsign's local Root CA once on your computer (green lock in Chrome/Safari/Firefox):
sudo callsign trust

# Invent a brand-new custom extension on the fly — hot-reloaded instantly:
callsign add api.john=8000
callsign add blog.home=3000
```

Now `https://plex.x`, `https://ha.x`, `https://api.john`, and `https://blog.home` all route to their exact local ports with valid, on-the-fly TLS certificates — and `.local` mDNS works automatically alongside them.

---

## Why Callsign?

* **Any custom extension, zero config:** Pick single-letter extensions (`.x`, `.a`, `.c`), personal names (`.john`, `.home`), or per-project namespaces (`.lab`, `.devbox`). Add a dotted name like `callsign add app.myext=3000` and Callsign automatically registers `.myext` across DNS, `/etc/hosts`, the reverse proxy, TLS cert minting, and mobile profiles.
* **Built-in Local HTTPS (Auto-CA on Port 443):** Automatically generates a persistent ECDSA P-256 Root CA and mints Apple-compliant (365-day) leaf certificates on the fly for your local domains — unlocking Passkeys/WebAuthn, service workers, clipboard APIs, and `Secure` cookies locally.
* **Works on every device — including stock Android & iOS:**
  * **macOS / Linux / Windows:** Instant `.local` via multi-alias mDNS (UDP 5353, with immediate `AAAA` NODATA so dual-stack clients never stall for 5 seconds) + `/etc/hosts` sync + authoritative DNS on port 53 + `callsign trust` for system-wide HTTPS.
  * **iPhone / iPad / Mac:** 1-click Split-DNS + Root CA `.mobileconfig` profile served at `http://<domain>.local/setup/ios.mobileconfig` covering all active extensions.
  * **Android (Chrome / Pixel / Samsung):** Lightweight open-source [Android Split-DNS Companion](./android) (`VpnService`) that routes only your local extensions to Callsign without touching normal internet traffic.
* **Safe by Default for Homelabs & Small Teams:**
  * Web hub mutations are **localhost-only by default** (read-only on LAN); unlock remote edits with `--admin-token <token>` or `--allow-lan-mutations`.
  * Built-in 3-Tier TLD Safety Guard blocks HSTS-preloaded TLDs (`.dev`, `.app`, `.page`), warns on delegated ICANN TLDs (`.com`, `.org`, `.net`, `.io`), and green-lights private custom suffixes.
  * Blocks proxying to Callsign's own loopback admin socket (`127.0.0.1:43199`), refuses non-private DNS queries, and supports `--peer-secret` HMAC authentication or `--no-peer-discovery` on shared networks.
* **Tailscale Split-Horizon DNS & MCP Ready:** Automatically detects Tailscale (`100.64.0.0/10`) for remote access and exposes an optional Model Context Protocol (MCP) server (`callsign mcp` and `/mcp`).

---

## Quickstart

### 1. Install (One-Liner or Build from Source)

```bash
# Linux / macOS (verifies SHA-256 checksum from GitHub Releases):
curl -fsSL https://raw.githubusercontent.com/cofys/Callsign/main/install.sh | sh

# Or build from source (Go 1.22+):
go build -o callsign ./cmd/callsign
```

On Linux, grant port 80, 443, and 53 binding so you don't need `sudo` every time:

```bash
sudo setcap 'cap_net_bind_service=+ep' $(which callsign)
```

### 2. Start Serving (HTTP + Local HTTPS)

```bash
# Single extension:
callsign serve plex=32400 ha=8123 nas=192.168.1.50:8080 --domain x

# Multiple extensions up front:
callsign serve plex=32400 api.john=8000 blog.home=3000 --domain x,john,home

# Small team / shared VLAN mode (token-protected web edits + authenticated peer discovery):
callsign serve --domain lab --admin-token "my-team-token" --peer-secret "shared-mesh-key"

# HTTP-only mode (if another proxy already owns port 443):
callsign serve plex=32400 --domain x --no-https
```

### 3. Trust the Local Root CA Once (for Green-Lock HTTPS)

```bash
# Installs Callsign's local Root CA into macOS Keychain, Linux ca-certificates, or Windows Root store:
sudo callsign trust

# Inspect CA path & SHA-256 fingerprint:
callsign trust --status

# Remove from OS trust store later:
sudo callsign trust --uninstall
```

### 4. Add, Inspect, or Remove Services Live (Hot-Reload)

```bash
# Add to your primary extension (.x):
callsign add jellyfin=8096

# Invent and route a new extension on the fly (.studio):
callsign add preview.studio=5173

# List active extensions, URLs, and live TCP health:
callsign ls

# Remove a service:
callsign rm preview.studio

# Check network interfaces, ports (80/443/53), Root CA, Tailscale, and TLD safety:
callsign doctor --domain studio
```

### 5. Install as a Background System Service (One Command)

Run Callsign automatically on boot across Linux (`systemd`), macOS (`launchd`), or Windows (`sc.exe`):

```bash
# Linux / macOS:
sudo callsign service install --domain x

# Check status or uninstall later:
callsign service status
sudo callsign service uninstall

# Preview the generated unit/plist without installing:
callsign service print --domain x
```

---

## Mobile Setup (iOS, macOS & Android)

### iPhone, iPad & Mac (1-Click Split-DNS + HTTPS Profile)
1. Open `http://<domain>.local` (e.g. `http://x.local`) in Safari on your Wi-Fi.
2. Tap **iOS/macOS DNS + HTTPS Profile** (`/setup/ios.mobileconfig`).
3. Install the profile in **Settings → General → VPN & Device Management**.
4. *(For HTTPS on iOS)* Enable full trust for the bundled Root CA under **Settings → General → About → Certificate Trust Settings → Callsign Local Root CA**.

### Stock Android (Companion APK)
Chrome on stock Android ignores mDNS in the address bar. Callsign solves this without router changes via the lightweight **Android Split-DNS Companion**:

* **Download APK:** [`callsign-companion-universal.apk`](./callsign-companion-universal.apk) (or grab it from the latest GitHub Release).
* **Auto-Discover:** Open the app on Wi-Fi and tap **Auto-Discover** — it finds your Callsign daemon(s) automatically and fills in the IP and custom extensions.
* **Evil-Twin Protected:** Before activating on any Wi-Fi, the companion verifies the daemon's cryptographic identity (`TXT _callsign.<domain>`). On untrusted public Wi-Fi, it stays dormant.
* **Optional Local HTTPS on Android:** Download `/setup/ca.crt` from the Callsign Hub and install it under **Settings → Security → Encryption & credentials → Install a certificate → CA certificate**.

---

## Running in Docker (`--net=host`)

Because Multicast DNS (`224.0.0.251:5353`) operates at Layer 2 on your physical LAN subnet, run Callsign with `--net=host` so multicast reaches your Wi-Fi devices and `127.0.0.1:<port>` targets resolve to host services:

```bash
docker run -d \
  --name callsign \
  --net=host \
  --restart unless-stopped \
  -v $(pwd)/callsign.yaml:/app/callsign.yaml \
  -v $(pwd)/ca:/data/ca \
  -v /etc/hosts:/etc/hosts \
  ghcr.io/cofys/callsign:latest serve plex=32400 api.john=8000 --domain x --ca-dir /data/ca
```

*(Note: mounting `/etc/hosts` is optional — omit it and pass `--no-hosts` if you don't want container-managed host entries.)*

---

## Architecture

| Subsystem | Port / Protocol | Responsibility |
| :--- | :--- | :--- |
| **Multi-Alias mDNS** (`internal/mdns`) | `UDP 224.0.0.251:5353` | Answers `A` + immediate `AAAA` NODATA for all `<service>.local` and `<domain>.local` names; coexists with `avahi-daemon` and `mDNSResponder` via `SO_REUSEPORT`. |
| **Authoritative Local DNS** (`internal/dnsserver`) | `UDP/TCP 53` | Resolves all active `*.<ext>` zones, blocks Browser DoH canaries (`use-application-dns.net`, `_dns.resolver.arpa`), forwards authenticated sibling peer zones (`--peer-secret`), and enforces a strict private-LAN/Tailscale ACL. |
| **Local HTTPS / Auto-CA** (`internal/localtls`) | `TCP 443` | Generates a persistent ECDSA P-256 Root CA, dynamically mints Apple-compliant leaf certs for authorized local domains via SNI, and installs OS trust with `callsign trust`. |
| **Reverse Proxy & Web Hub** (`internal/proxy`, `internal/dashboard`) | `TCP 80 & 443` | Host-based HTTP/HTTPS/WebSocket reverse proxy with friendly auto-retrying 502 pages, read-only-by-default LAN dashboard (`--admin-token`), live TCP health probes, `/setup/ca.crt`, and bundled `.mobileconfig` generator. |
| **Hosts Sync** (`internal/hosts`) | `/etc/hosts` | Maintains a clean fenced `# BEGIN CALLSIGN` … `# END CALLSIGN` block for host-local resolution, cleaned up automatically on exit. |
| **Service Installer** (`internal/service`) | `systemd` / `launchd` / `sc.exe` | One-command background service installation and lifecycle management. |
| **MCP Server** (`internal/mcp`) | `stdio` & `/mcp` | Read-only by default (`list_services`, `get_topology`, `callsign://topology`); opt-in mutations with `--allow-agent-mutations` and `--agent-token`. |

---

## License

[MIT](./LICENSE)
