# Callsign

**Create any custom domain extension on your local network — with built-in HTTP & Local HTTPS in one command.**

*Single-binary Go 1.22+ daemon · Open-source Kotlin Android Companion · Linux, macOS, Windows, iOS & Android · MIT License*

Callsign replaces `http://192.168.1.50:32400` port bookmarks with clean custom local domains — `https://plex.x`, `https://api.john`, `https://blog.home`, and `https://plex.local` — across every laptop, iPhone, Mac, Windows PC, and Android phone without touching your router.

```bash
# 1. Install + one-command setup (trusts local HTTPS CA + starts background service):
sudo callsign setup

# 2. Add any app — or invent a brand-new custom extension on the fly:
callsign add plex=32400
callsign add api.john=8000
callsign add blog.home=3000
```

Now `https://plex.x`, `https://api.john`, and `https://blog.home` all route to their exact local ports with valid, on-the-fly TLS certificates.

---

## Install (One-Liner)

### Linux & macOS
```bash
curl -fsSL https://raw.githubusercontent.com/cofys/Callsign/main/install.sh | sh
sudo callsign setup
```

### Windows (PowerShell)
```powershell
irm https://raw.githubusercontent.com/cofys/Callsign/main/install.ps1 | iex
# Then in an Administrator PowerShell:
callsign setup
```

### Build from Source (Go 1.22+)
```bash
go build -o callsign ./cmd/callsign
```

---

## Connect Phones & Other Devices (`http://<LAN_IP>/setup`)

Open **`http://<LAN_IP>/setup`** from any phone or laptop — it automatically detects the OS and shows the exact 1-tap setup:

* **Already using Tailscale? (Zero-App, Works Anywhere — Wi-Fi & 5G):**
  Add your Callsign host's Tailscale IP (`100.x.y.z`) once in **Tailscale Admin → DNS → Custom Nameservers** with **Restrict to domain** set to your extension(s) (`x`, `john`, `home`). Every phone and laptop on your tailnet resolves `https://plex.x` automatically from anywhere — **no Android companion app or iOS profile needed**.
* **iPhone, iPad & Mac (1-Tap Profile):**
  Tap **Install DNS + HTTPS Profile** (`/setup/ios.mobileconfig`), install it in Settings, and toggle on **Callsign Local Root CA** under **Settings → General → About → Certificate Trust Settings**.
* **Android (Without Tailscale):**
  Download the lightweight [Android Split-DNS Companion](./android) APK from `/setup` (or [`callsign-companion-universal.apk`](./callsign-companion-universal.apk)) and tap **Auto-Configure App**. It routes only local DNS queries, stays dormant on public Wi-Fi (Evil-Twin protected), and automatically syncs all custom extensions from your daemon.
* **Whole-Home Router DNS (Zero-App on Wi-Fi):**
  Set your router's DHCP Primary DNS once to your Callsign host's LAN IP so every device on Wi-Fi works automatically.

---

## Everyday CLI Commands

```bash
# Run interactively instead of as a background service:
callsign serve plex=32400 api.john=8000 --domain x

# Small-team / shared VLAN mode (token-protected web edits + authenticated peer discovery):
callsign serve --domain lab --admin-token "my-team-token" --peer-secret "shared-mesh-key"

# Add, list, or remove services live (hot-reloads DNS, mDNS, /etc/hosts, and TLS):
callsign add jellyfin=8096
callsign add preview.studio=5173
callsign ls
callsign rm preview.studio

# Manage the local HTTPS Root CA or OS background service (systemd / launchd / Windows Task Scheduler):
sudo callsign trust              # install CA into OS trust store
callsign trust --status          # show CA path & SHA-256 fingerprint
callsign service status          # check background daemon
sudo callsign service uninstall  # remove background daemon

# Check interfaces, ports (80/443/53), Root CA, Tailscale, and TLD safety:
callsign doctor --domain studio
```

---

## Safe by Default (Homelabs & Small Teams)

* **Read-Only LAN Web Hub by Default:** Non-loopback LAN/Tailscale clients can view services and open `/setup`, while adding/removing services requires either the local CLI, `--admin-token <token>`, or explicit `--allow-lan-mutations`.
* **Built-in 3-Tier TLD Safety Guard:** Blocks HSTS-preloaded TLDs (`.dev`, `.app`, `.page`), warns on delegated ICANN public TLDs (`.com`, `.org`, `.net`, `.io`), and green-lights private custom suffixes.
* **Hardened Networking:** Refuses public internet DNS queries (RFC 1918 + Tailscale CGNAT ACL), blocks proxying to Callsign's loopback admin socket (`127.0.0.1:43199`), blocks browser DoH canaries (`use-application-dns.net`, `_dns.resolver.arpa`), and supports `--peer-secret` HMAC authentication or `--no-peer-discovery` on shared networks.

---

## Running in Docker (`--net=host`)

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

---

## License

[MIT](./LICENSE)
