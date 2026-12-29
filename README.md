# Callsign

**Create any custom domain extension on your local network — in one command.**

*Single-binary Go 1.22+ daemon · Open-source Kotlin Android Companion · MIT License*

Callsign replaces `http://192.168.1.50:32400` port bookmarks with clean custom local domains — `http://plex.x`, `http://api.john`, `http://blog.home`, and `http://plex.local` — across every laptop, iPhone, Mac, and Android phone on your Wi-Fi without touching your router.

```bash
# Start serving with your primary extension (.x) and map services:
callsign serve plex=32400 ha=8123 --domain x

# Invent a brand-new custom extension on the fly — hot-reloaded instantly:
callsign add api.john=8000
callsign add blog.home=3000
```

Now `http://plex.x`, `http://ha.x`, `http://api.john`, and `http://blog.home` all route to their exact local ports — and `.local` mDNS works automatically alongside them.

---

## Why Callsign?

* **Any custom extension, zero config:** Pick single-letter extensions (`.x`, `.a`, `.c`), personal names (`.john`, `.home`), or per-project namespaces (`.lab`, `.devbox`). Add a dotted name like `callsign add app.myext=3000` and Callsign automatically registers `.myext` across DNS, `/etc/hosts`, the reverse proxy, and mobile profiles.
* **Works on every device — including stock Android & iOS:**
  * **macOS / Linux / Windows:** Instant `.local` via multi-alias mDNS (UDP 5353, with immediate `AAAA` NODATA so dual-stack clients never stall for 5 seconds) + local `/etc/hosts` sync + authoritative DNS on port 53.
  * **iPhone / iPad / Mac:** 1-click Split-DNS `.mobileconfig` profile served at `http://<domain>.local/setup/ios.mobileconfig` covering all active extensions.
  * **Android (Chrome / Pixel / Samsung):** Lightweight open-source [Android Split-DNS Companion](./android) (`VpnService`) that routes only your local extensions to Callsign without touching normal internet traffic.
* **Built-in 3-Tier TLD Safety Guard:** Blocks HSTS-preloaded TLDs (`.dev`, `.app`, `.page`, etc.) that browsers force to HTTPS, warns on delegated ICANN public TLDs (`.com`, `.org`, `.net`, `.io`, etc.), and green-lights safe private/custom suffixes.
* **Zero-dependency embedded Web Hub:** Open `http://<domain>.local` to see live TCP health latency, add/remove services, scan QR codes, or download the iOS/Android profiles.
* **Multi-Daemon Peer Discovery:** Running Callsign on multiple machines? Daemons automatically discover sibling peers on the LAN via `/api/identity` and forward queries for each other's custom extensions and `.local` misses.
* **Tailscale Split-Horizon DNS & MCP Ready:** Automatically detects Tailscale (`100.64.0.0/10`) for remote access and exposes an optional Model Context Protocol (MCP) server (`callsign mcp` and `/mcp`).

---

## Quickstart

### 1. Build from Source (Go 1.22+)

```bash
go build -o callsign ./cmd/callsign
```

On Linux, grant port 80 and 53 binding so you don't need `sudo` every time:

```bash
sudo setcap 'cap_net_bind_service=+ep' ./callsign
```

### 2. Start Serving

```bash
# Single extension:
./callsign serve plex=32400 ha=8123 nas=192.168.1.50:8080 --domain x

# Multiple extensions up front:
./callsign serve plex=32400 api.john=8000 blog.home=3000 --domain x,john,home
```

### 3. Add, Inspect, or Remove Services Live (Hot-Reload)

```bash
# Add to your primary extension (.x):
callsign add jellyfin=8096

# Invent and route a new extension on the fly (.studio):
callsign add preview.studio=5173

# List active extensions, URLs, and live TCP health:
callsign ls

# Remove a service:
callsign rm preview.studio

# Check network interfaces, ports, Tailscale, and TLD safety:
callsign doctor --domain studio
```

### 4. Install as a Background System Service (One Command)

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

### iPhone, iPad & Mac (1-Click Split-DNS Profile)
1. Open `http://<domain>.local` (e.g. `http://x.local`) in Safari on your Wi-Fi.
2. Tap **Download iOS/macOS DNS Profile** (`/setup/ios.mobileconfig`).
3. Install the profile in **Settings → General → VPN & Device Management**. Every active custom extension on your daemon resolves immediately without modifying your router.

### Stock Android (Companion APK)
Chrome on stock Android ignores mDNS in the address bar. Callsign solves this without router changes via the lightweight **Android Split-DNS Companion**:

* **Download APK:** [`callsign-companion-universal.apk`](./callsign-companion-universal.apk) (or grab it from the latest GitHub Release).
* **Auto-Discover:** Open the app on Wi-Fi and tap **Auto-Discover** — it finds your Callsign daemon(s) automatically and fills in the IP and custom extensions.
* **Evil-Twin Protected:** Before activating on any Wi-Fi, the companion verifies the daemon's cryptographic identity (`TXT _callsign.<domain>`). On untrusted public Wi-Fi, it stays dormant.
* **Split-DNS Only:** Normal internet traffic never passes through the tunnel.

---

## Running in Docker (`--net=host`)

Because Multicast DNS (`224.0.0.251:5353`) operates at Layer 2 on your physical LAN subnet, run Callsign with `--net=host` so multicast reaches your Wi-Fi devices and `127.0.0.1:<port>` targets resolve to host services:

```bash
docker run -d \
  --name callsign \
  --net=host \
  --restart unless-stopped \
  -v $(pwd)/callsign.yaml:/app/callsign.yaml \
  -v /etc/hosts:/etc/hosts \
  ghcr.io/cofys/callsign:latest serve plex=32400 api.john=8000 --domain x
```

*(Note: mounting `/etc/hosts` is optional — omit it and pass `--no-hosts` if you don't want container-managed host entries.)*

---

## Architecture

| Subsystem | Port / Protocol | Responsibility |
| :--- | :--- | :--- |
| **Multi-Alias mDNS** (`internal/mdns`) | `UDP 224.0.0.251:5353` | Answers `A` + immediate `AAAA` NODATA for all `<service>.local` and `<domain>.local` names; coexists with `avahi-daemon` and `mDNSResponder` via `SO_REUSEPORT`. |
| **Authoritative Local DNS** (`internal/dnsserver`) | `UDP/TCP 53` | Resolves all active `*.<ext>` zones, blocks Browser DoH canaries (`use-application-dns.net`, `_dns.resolver.arpa`), forwards sibling peer zones, and enforces a strict private-LAN/Tailscale ACL. |
| **Reverse Proxy & Web Hub** (`internal/proxy`, `internal/dashboard`) | `TCP 80` | Host-based HTTP/WebSocket reverse proxy with friendly auto-retrying 502 pages, dark-mode dashboard, live TCP health probes, and `.mobileconfig` generator. |
| **Hosts Sync** (`internal/hosts`) | `/etc/hosts` | Maintains a clean fenced `# BEGIN CALLSIGN` … `# END CALLSIGN` block for host-local resolution, cleaned up automatically on exit. |
| **Service Installer** (`internal/service`) | `systemd` / `launchd` / `sc.exe` | One-command background service installation and lifecycle management. |
| **MCP Server** (`internal/mcp`) | `stdio` & `/mcp` | Read-only by default (`list_services`, `get_topology`, `callsign://topology`); opt-in mutations with `--allow-agent-mutations` and `--agent-token`. |

---

## License

[MIT](./LICENSE)
