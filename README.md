# Tossbox

Self-hosted **throwaway devices**. Click "Create device", pick an OS template, RAM, CPU and storage, and get a VM, container, macOS VM or phone with SSH / RDP / VNC / ADB credentials a few moments later. Use it remotely or from CI, then throw it away.

Tossbox is built like a game-server panel:

| Component | Repo | Role |
|---|---|---|
| **Dashboard** | this repo | Web UI, REST API, scheduler, gateway (Docker) |
| **Node agent** | [tb-agent](https://github.com/finn-freitag/tb-agent) | Runs on each host and creates devices via drivers (libvirt, docker-qemu, lxc, incus-vm, proxmox, hyperv, microvm, android, orchard, usb-phone) |
| **Templates** | [tb-templates](https://github.com/finn-freitag/tb-templates) | OS templates ("eggs") and golden image builds |
| **Protocol** | [tb-proto](https://github.com/finn-freitag/tb-proto) | gRPC contract between dashboard and agents |

## How traffic flows

```
client ──► dashboard-host:40001 ──(your network, e.g. Tailscale)──► node:40001 ──► device:3389
             gateway                                                agent
```

- Every exposed service of a device (SSH, RDP, VNC, ADB, HTTP, HTTPS) gets its own port from `TOSSBOX_PORT_RANGE`. The gateway on the dashboard host listens on it and forwards to the **same port** on the node, where the agent forwards to the device.
- Each device gets a hostname under the base domain, e.g. `machine1.servers.example.com`. For SSH/RDP/VNC the port selects the device. Ports 80/443 of the device are reachable through the name itself: HTTP is routed by Host header, HTTPS by SNI (TLS passthrough).
- The dashboard has to reach every node's address (e.g. its Tailscale IP). Setting that up is your job; Tossbox treats the address as reachable.

## Quick start

1. **DNS:** point a wildcard record at the dashboard host:
   ```
   *.servers.example.com.   A   203.0.113.10
   dashboard.example.com.   A   203.0.113.10
   ```
2. **Configure:**
   ```bash
   curl -LO https://raw.githubusercontent.com/finn-freitag/tossbox/main/docker-compose.yml
   curl -L -o .env https://raw.githubusercontent.com/finn-freitag/tossbox/main/.env.example
   ```
   Edit `.env`: at least `TOSSBOX_BASE_DOMAIN`, `POSTGRES_PASSWORD`, `TOSSBOX_ADMIN_PASSWORD` and `TOSSBOX_SECRET_KEY` (`openssl rand -hex 32`).
3. **Start:**
   ```bash
   docker compose up -d
   ```
   The UI runs on `http://<host>:8080`, and on `https://dashboard.example.com` if `TOSSBOX_DASHBOARD_HOST` and `TOSSBOX_ACME_EMAIL` are set.
4. **Open the firewall** for TCP 80, 443, 7443 (agents) and the port range (default 40000–49999).

The container uses `network_mode: host`, because the gateway opens and closes ports at runtime.

### Already running a reverse proxy on 80/443?

Either set `TOSSBOX_GATEWAY_HTTP_LISTEN` / `TOSSBOX_GATEWAY_HTTPS_LISTEN` to other ports and let your proxy forward `*.servers.example.com` there (HTTPS as TCP/SNI passthrough), or move your proxy to other ports and set `TOSSBOX_GATEWAY_FALLBACK_HTTP` / `TOSSBOX_GATEWAY_FALLBACK_HTTPS` so Tossbox forwards all unknown hosts to it.

## Adding a node

1. In the dashboard, open **Nodes → Add node**. Enter a name and the address the dashboard host uses to reach the node (e.g. `100.64.0.12`).
2. Copy the enrollment token (`tb1.…`, valid 7 days, single use) and the agent endpoint (`dashboard.example.com:7443`).
3. Install [tb-agent](https://github.com/finn-freitag/tb-agent) on the node and put both into its `node.yaml`. On first start the agent pins the dashboard CA from the token, gets a client certificate and connects over mTLS.

Regenerating a node's token revokes its certificate; the agent has to enroll again.

The agent endpoint name must be in the dashboard's gRPC certificate: `TOSSBOX_DASHBOARD_HOST` is added automatically, other names/IPs go into `TOSSBOX_GRPC_HOSTS`.

## Optional: Guacamole

Browser access to RDP/VNC/SSH via Apache Guacamole, loosely coupled through its JSON auth extension:

```bash
# .env
TOSSBOX_GUACAMOLE_URL=https://guacamole.servers.example.com/guacamole
TOSSBOX_GUACAMOLE_JSON_SECRET=$(openssl rand -hex 16)
```
```bash
docker compose --profile guacamole up -d
```

The gateway serves `guacamole.<base domain>` (TLS via ACME when enabled), and each device gets an **Open in Guacamole** button. The dashboard signs a short-lived login that opens the device's connection directly and also carries the user's other devices, so several Guacamole tabs for different devices work side by side. Guacamole needs no user database. guacd connects to the node address directly.

When the gateway serves the Guacamole host, logins go through a small page on that host (`/.tossbox/guacamole-login`) that starts a fresh Guacamole session for each login. This is on automatically with ACME. If another reverse proxy terminates TLS and forwards the Guacamole host to the gateway, set `TOSSBOX_GUACAMOLE_LOGIN_HELPER=true`. Leave it off if your proxy sends the Guacamole host straight to the Guacamole container.

## Backups, templates, resizing and moving devices

Nodes with a current tb-agent (protocol v0.9) offer, depending on the driver:

- **Backups** on the node, manual or scheduled, and **off-node backups**: a copy is uploaded to the dashboard's artifact storage. Off-node backups survive deleting the device or the node, show up under **My backups**, can be downloaded (a tar/tar.zst archive with the disk images, see [docs/API.md](docs/API.md#off-node-backups)) and restored as a new device on any node with the same driver and architecture. Admins choose whether off-node copies are optional, on by default or forced, and how long backups of deleted devices are kept.
- **Save as template**: capture a device (or one of its backups), optionally generalized, as a personal template. It appears in **Create device** for its owner; admins can share it with everyone.
- **Resize**: change vCPUs, RAM and CPU cap, grow the disk. Changes the driver can't apply live are applied at the next restart, or right away with an automatic restart.
- **Moving devices and draining nodes** (admins): move a device to another node (same hostname, ports and password; it is stopped meanwhile), or drain a node to move everything that can be moved and see what can't.

## Folders, tags, priorities and RAM accounting

- **Folders and tags:** each user can group devices in named folders (optional colour, default priority, sort order; a device is in at most one) and label them with free-form tags. The device list groups and filters by folder and tag (`tb folder`, `tb mv`, `tb tag`).
- **Only running devices use RAM.** A node's RAM and CPU are reserved by running devices only; stopped devices still count for storage and for the user's machine and storage quota, while a user's RAM and vCPU quota counts running devices (starting a device checks it again). Starting, creating or resizing a device checks the node's free RAM; admins can allow overallocation per node (**Nodes → Edit → RAM overcommit**, e.g. 1.5 = 150% of the node's RAM limit) or globally (**Settings**). The Nodes page shows RAM allocated vs. limit vs. measured.
- **Priorities and preemption:** devices have a priority (`low`, `normal` (default), `high`, `critical`), their own or their folder's default. When a node lacks RAM, the dashboard offers to stop running devices with a lower priority (lowest first, then the most recently started); users confirm in the UI or retry with `--preempt` / `"preempt": true`. Users can stop their own lower-priority devices, admins can allow other users' devices (setting `cross_user_preemption`) and can stop anything below `critical`; only admins assign `critical`, which is never stopped automatically. Optional **shedding** stops the lowest-priority device of a node whose host RAM stays above a threshold (default 95%) for 60 s. Preempted devices show "stopped by preemption", send the `device.preempted` notification and are logged. Details: [docs/API.md](docs/API.md#priorities-and-preemption).

### Artifact storage

The dashboard is the hub for everything kept off the nodes. Agents upload and download over the existing mTLS gRPC connection with short-lived tokens bound to node, artifact and direction. Payloads are stored in one of:

| `TOSSBOX_ARTIFACTS_BACKEND` | Where |
|---|---|
| `local` (default) | Files in `TOSSBOX_ARTIFACTS_DIR` (`/artifacts`, a volume in docker-compose.yml; mount a large disk there) |
| `s3` | Any S3-compatible bucket (AWS, MinIO, Garage, SeaweedFS, Ceph RGW, ...) |
| `restic` | A restic repository (local, sftp, S3, rest-server, ...): encrypted and deduplicated. The image ships the `restic` binary |

Changing the backend later doesn't migrate existing artifacts; they remain where they were stored and are only readable with the old backend.

## Configuration reference

All configuration uses environment variables (see [.env.example](.env.example)).

| Variable | Default | Description |
|---|---|---|
| `TOSSBOX_DATABASE_URL` | `postgres://tossbox:tossbox@127.0.0.1:5432/tossbox?sslmode=disable` | PostgreSQL connection string |
| `TOSSBOX_DATA_DIR` | `/data` | CA, generated secret key, ACME cache |
| `TOSSBOX_SECRET_KEY` | generated | 32 bytes (hex/base64) for AES-GCM encryption of device passwords and license keys |
| `TOSSBOX_BASE_DOMAIN` | `servers.localhost` | Wildcard base domain for device hostnames |
| `TOSSBOX_DASHBOARD_HOST` | | Dashboard hostname served by the gateway on 80/443 |
| `TOSSBOX_PUBLIC_URL` | | Public dashboard URL (`https://…` enables secure cookies) |
| `TOSSBOX_SECURE_COOKIES` | `auto` | `true`/`false`/`auto` (auto = public URL is https) |
| `TOSSBOX_SESSION_TTL` | `720h` | Login session lifetime |
| `TOSSBOX_HTTP_LISTEN` | `:8080` | UI/API listener |
| `TOSSBOX_GRPC_LISTEN` | `:7443` | Agent listener |
| `TOSSBOX_GRPC_HOSTS` | | Extra names/IPs for the gRPC TLS certificate |
| `TOSSBOX_GRPC_ENDPOINT` | `<dashboard host>:7443` | Endpoint shown to admins when adding nodes |
| `TOSSBOX_PORT_RANGE` | `40000-49999` | Device service ports (gateway and nodes) |
| `TOSSBOX_GATEWAY_HTTP_LISTEN` | `:80` | Host-based HTTP routing (empty = off) |
| `TOSSBOX_GATEWAY_HTTPS_LISTEN` | `:443` | SNI-based HTTPS routing (empty = off) |
| `TOSSBOX_GATEWAY_PUBLIC_ADDRESS` | `0.0.0.0` | Bind address for exposure `public` |
| `TOSSBOX_GATEWAY_TAILSCALE_ADDRESS` | | Bind address for exposure `tailscale` (empty = disabled) |
| `TOSSBOX_GATEWAY_FALLBACK_HTTP` | | `host:port` for unknown hosts on :80 |
| `TOSSBOX_GATEWAY_FALLBACK_HTTPS` | | `host:port` for unknown SNI on :443 (passthrough) |
| `TOSSBOX_GATEWAY_RATE_LIMIT` | `60` | New connections per source IP per minute on device ports |
| `TOSSBOX_ACME_EMAIL` | | Enables Let's Encrypt for the dashboard and Guacamole hosts |
| `TOSSBOX_ACME_DIRECTORY_URL` | Let's Encrypt | e.g. the staging directory |
| `TOSSBOX_ACME_CACHE_DIR` | `<data dir>/acme` | Certificate cache |
| `TOSSBOX_TEMPLATE_SOURCES` | tb-templates catalog | Comma separated `catalog.json` URLs or YAML directories |
| `TOSSBOX_ADMIN_USERNAME` / `_PASSWORD` | `admin` / – | Initial admin (only when no users exist) |
| `TOSSBOX_GUACAMOLE_URL` | | Public Guacamole URL (enables the integration) |
| `TOSSBOX_GUACAMOLE_JSON_SECRET` | | 32 hex chars, shared with Guacamole's `JSON_SECRET_KEY` |
| `TOSSBOX_GUACAMOLE_UPSTREAM` | `http://127.0.0.1:8081` | Where the gateway reaches the Guacamole container |
| `TOSSBOX_GUACAMOLE_LOGIN_HELPER` | `auto` | `true` when the gateway serves the Guacamole host behind another proxy (`auto` = on with ACME) |
| `TOSSBOX_TRUSTED_PROXIES` | | Comma separated IPs/CIDRs of reverse proxies in front of Tossbox (e.g. `127.0.0.1,172.16.0.0/12`). Their `X-Forwarded-For` is used for login rate limiting, audit IPs and HTTP allowlists |
| `TOSSBOX_ARTIFACTS_BACKEND` | `local` | Artifact storage: `local`, `s3` or `restic` |
| `TOSSBOX_ARTIFACTS_DIR` | `<data dir>/artifacts` (`/artifacts` in the image) | `local` backend directory |
| `TOSSBOX_ARTIFACTS_MAX_SIZE_GB` | `500` | Largest single artifact |
| `TOSSBOX_ARTIFACTS_TOKEN_TTL` | `24h` | Lifetime of agent transfer tokens (refreshed automatically) |
| `TOSSBOX_ARTIFACTS_S3_ENDPOINT` | | `host:port` or `https://host:port` |
| `TOSSBOX_ARTIFACTS_S3_REGION` / `_BUCKET` / `_PREFIX` | | Bucket (must exist) and key prefix |
| `TOSSBOX_ARTIFACTS_S3_ACCESS_KEY` / `_SECRET_KEY` (`_SECRET_KEY_FILE`) | | Credentials |
| `TOSSBOX_ARTIFACTS_S3_PATH_STYLE` | `auto` | `true` for MinIO and most self-hosted servers, `false` for virtual-hosted buckets |
| `TOSSBOX_ARTIFACTS_S3_INSECURE` | `false` | Plain HTTP when the endpoint has no scheme |
| `TOSSBOX_ARTIFACTS_S3_PART_SIZE_MB` | `64` | Multipart chunk (buffered in memory per upload; max object = 10 000 parts) |
| `TOSSBOX_ARTIFACTS_RESTIC_REPOSITORY` | | Repository, created if missing; backend credentials via restic's own variables |
| `TOSSBOX_ARTIFACTS_RESTIC_PASSWORD` (`_PASSWORD_FILE`) | | Repository password |
| `TOSSBOX_ARTIFACTS_RESTIC_BINARY` | `restic` | Path of the restic binary |
| `TOSSBOX_LOG_LEVEL` / `_FORMAT` | `info` / `text` | `debug`…`error` / `text`, `json` |
| `TOSSBOX_SMTP_HOST` / `_PORT` | – / `587` (`465` with `tls`) | Mail server for email notifications (empty = email channels off) |
| `TOSSBOX_SMTP_USERNAME` / `_PASSWORD` | | SMTP login (optional) |
| `TOSSBOX_SMTP_FROM` | | Sender, e.g. `TossBox <tossbox@example.com>` (required with a host) |
| `TOSSBOX_SMTP_TLS` | `starttls` | `starttls` (required), `tls` (implicit TLS) or `none` (local relays only) |
| `TOSSBOX_OIDC_ISSUER` | | OpenID Connect issuer URL, exactly as the provider reports it (enables single sign-on) |
| `TOSSBOX_OIDC_CLIENT_ID` / `_CLIENT_SECRET` | | OIDC client credentials |
| `TOSSBOX_OIDC_SCOPES` | `openid,profile,email` | Requested scopes (add `groups` for group checks) |
| `TOSSBOX_OIDC_BUTTON_LABEL` | `Sign in with SSO` | Login button text |
| `TOSSBOX_OIDC_REDIRECT_URL` | `<public URL>/api/auth/oidc/callback` | Redirect URI registered at the provider |
| `TOSSBOX_OIDC_USERNAME_CLAIM` | `preferred_username` | Claim new usernames are taken from |
| `TOSSBOX_OIDC_GROUPS_CLAIM` | `groups` | Claim with the user's groups |
| `TOSSBOX_OIDC_ALLOWED_GROUPS` | | **Set this unless the issuer is private to you.** Only members of these groups (comma separated) may log in |
| `TOSSBOX_OIDC_ADMIN_GROUPS` | | Members become admins, everybody else users, on every login |
| `TOSSBOX_OIDC_AUTO_CREATE` | `true` | Create unknown users on first login (quota: Settings → new user quota) |
| `TOSSBOX_OIDC_LINK_BY_EMAIL` | `false` | Link a first login to the local user with the same **verified** email (also admins!) |
| `TOSSBOX_PASSWORD_LOGIN` | `true` | `false` = only single sign-on (API tokens still work) |

Runtime settings such as overcommit, preemption and memory shedding, default services, password length, default TTL, public VNC and the off-node backup policy are edited by admins in the UI (**Settings**) and stored in the database.

## Security notes

- Passwords are generated per device (≥ 20 characters, letters, digits and `-_.`), shown only to the owner and admins, and stored encrypted.
- Webhook and ntfy notification channels may not target loopback or private networks by default (**Settings → Block private notification targets**, on for new installs; an already saved value is kept). Otherwise any user could probe and POST to hosts inside your network. Turn it off only when all users are trusted and need internal targets.
- Behind a reverse proxy, set `TOSSBOX_TRUSTED_PROXIES`. Otherwise every request seems to come from the proxy: failed logins from anyone then lock out everyone for 10 minutes, and HTTP allowlists see the proxy's address.
- adb on redroid gives a root shell in a privileged container. Android devices therefore require adb authentication: users add their `~/.android/adbkey.pub` under **Profile → ADB keys**, and only those keys can connect to devices they create afterwards. Public ADB exposure is still off by default (**Settings → Allow public ADB**); prefer Tailscale exposure or an allowlist.
- Templates with `local:` images (e.g. Windows golden images: `*.qcow2` for libvirt and Proxmox, `*.vhdx` for Hyper-V; the file name is per driver) are only scheduled on nodes that report that image;
- Placement only requires the services a device actually gets: without an explicit service list a device gets the default services its driver offers (no VNC on Incus VMs, Proxmox and Hyper-V), an explicitly requested service the driver lacks is rejected. Drivers that report themselves unhealthy (the node page shows their message) are skipped, as are backends a node doesn't offer: the Android emulator's arm64 variants run on macOS nodes only. Network policy `offline`, backups, off-node backups, saving as template, resize and password reset are offered per driver as the agent reports them (e.g. no password reset on Hyper-V, Proxmox backups only with a backup storage). Personal templates and off-node backups are bound to driver, backend and architecture; a Hyper-V VHDX artifact only runs on Hyper-V nodes.
 GPU requests only go to drivers whose GPU the guest family can use.
- Devices can be created with the `offline` network policy (no outbound traffic at all, still reachable through their services), and can share the node's GPU. See the tb-agent README.
- Node agents only accept device port connections from the dashboard and private networks by default (`allowed_sources` in node.yaml), so the gateway's allowlists and rate limits can't be bypassed from the internet.
- VNC is off by default. Classic VNC auth only uses 8 password characters and isn't encrypted, so prefer Guacamole, an SSH tunnel or Tailscale exposure.
- The gateway rate-limits new connections per source IP on device ports. Devices can have an IP allowlist.
- Artifact transfers need the node's client certificate and a token from the device spec that is bound to that node, artifact and direction and expires (24 h by default). Tokens are HMACs the dashboard can recompute; only their hash is stored and compared in constant time. Tokens of a device are revoked when it is deleted. Uploads are size- and quota-limited and only stored after their sha256 and size were verified. Off-node backups contain the device's disks unencrypted (as on the node), so protect the artifact storage like the nodes (or use the restic backend).
- API tokens (`tbt_…`) and sessions are stored as hashes. Cookie-authenticated writes require the `X-Tossbox-CSRF: 1` header.

## Sharing, notifications and extending

- **Sharing:** on a device page, **Share** gives other users access by username: `viewer` (status only), `user` (credentials, console, power) or `manager` (also extend, rename, allowlist, backups, password reset). Only the owner and admins delete, share or set the TTL. Shared devices count against the owner's quota.
- **Notifications:** under **Profile → Notifications** users add webhook, ntfy or email channels and pick events (device expires soon, ready, expired, deleted, failed, backup created/failed). Admins can add global channels (also node offline/online) under **Settings**. Email needs `TOSSBOX_SMTP_*`; links need `TOSSBOX_PUBLIC_URL`.
- **Extend:** devices with a TTL have an **Extend** button (+1 h, +4 h, custom) within the owner's maximum TTL. Expiry notifications carry a signed one-click link (ntfy "Extend 1h" button; in emails it opens a confirmation page). Each link works once, for one device, until it expires.
- **Webhook security:** webhook and ntfy URLs must be http(s); link-local addresses (cloud metadata) are always refused, and **Settings → Block private notification targets** also refuses loopback and private networks (checked at connect time, redirects are not followed). It is on by default (new installs); turn it off only if all users are trusted and need internal targets.

## Single sign-on (OIDC)

Register TossBox as a confidential OpenID Connect client (authorization code flow; TossBox uses PKCE, `state` and `nonce`) with the redirect URI `https://dashboard.example.com/api/auth/oidc/callback`, then set `TOSSBOX_PUBLIC_URL` and:

```bash
# Authentik: Applications -> Providers -> OAuth2/OpenID Provider (confidential client).
# The issuer is the provider's "OpenID Configuration Issuer" (ends with a slash).
TOSSBOX_OIDC_ISSUER=https://auth.example.com/application/o/tossbox/
TOSSBOX_OIDC_CLIENT_ID=...
TOSSBOX_OIDC_CLIENT_SECRET=...
TOSSBOX_OIDC_BUTTON_LABEL=Sign in with Authentik
TOSSBOX_OIDC_ADMIN_GROUPS=tossbox-admins   # Authentik sends groups with the profile scope
```

```yaml
# Authelia (configuration.yml), then TOSSBOX_OIDC_ISSUER=https://auth.example.com
identity_providers:
  oidc:
    clients:
      - client_id: tossbox
        client_name: TossBox
        client_secret: '$pbkdf2-sha512$...'   # authelia crypto hash generate
        authorization_policy: two_factor
        require_pkce: true
        pkce_challenge_method: S256
        redirect_uris: ['https://dashboard.example.com/api/auth/oidc/callback']
        scopes: [openid, profile, email, groups]
        token_endpoint_auth_method: client_secret_basic
```
```bash
TOSSBOX_OIDC_SCOPES=openid,profile,email,groups   # Authelia returns these claims via userinfo, which TossBox reads
TOSSBOX_OIDC_ALLOWED_GROUPS=tossbox
```

```bash
# Pocket ID: OIDC Clients -> Add (callback URL as above, PKCE on).
TOSSBOX_OIDC_ISSUER=https://id.example.com
TOSSBOX_OIDC_CLIENT_ID=...
TOSSBOX_OIDC_CLIENT_SECRET=...
TOSSBOX_OIDC_SCOPES=openid,profile,email,groups
TOSSBOX_OIDC_BUTTON_LABEL=Sign in with Pocket ID
```

Logins are matched by issuer and subject. A first login is linked to an existing local user only if `TOSSBOX_OIDC_LINK_BY_EMAIL=true` (off by default: whoever controls a verified address at the provider would take over the local account with that email, including admins) and the provider marks the email as verified (admins set user emails in **Users**); otherwise a new user is created (`TOSSBOX_OIDC_AUTO_CREATE`, on by default: everybody who can authenticate at the issuer gets an account, so restrict access with `TOSSBOX_OIDC_ALLOWED_GROUPS` or the provider's application assignment, or set `AUTO_CREATE=false` and pre-create users) with the quota from **Settings → New user quota**. With `TOSSBOX_PASSWORD_LOGIN=false` the password form disappears; to recover from a broken provider set it back to `true` and restart.

## API

See [docs/API.md](docs/API.md). Automation uses `Authorization: Bearer tbt_…`. Devices created with an API token need a `ttl_hours` (configurable).

## Command line and CI

`tb` is the command-line client for the API ([docs/CLI.md](docs/CLI.md)); binaries for Linux, macOS and Windows are on the releases page, and it is packaged as a Nix flake (`nix run github:finn-freitag/tossbox -- version`, see [docs/CLI.md](docs/CLI.md#nix--nixos)).

```bash
tb login https://servers.example.com
tb create debian-13 --ttl 4h && tb ssh      # waits until the device is ready
tb ssh -- make test                          # remote command, exit code passed through
tb rm --yes
```

In CI, set `TOSSBOX_URL` and `TOSSBOX_TOKEN` instead of `tb login`; `--json`, `--format` and documented exit codes make it scriptable. For GitHub Actions there is an action that creates a device for the job and deletes it afterwards ([action/README.md](action/README.md)):

```yaml
- id: box
  uses: finn-freitag/tossbox/action@v1.0.0
  with:
    url: https://servers.example.com
    token: ${{ secrets.TOSSBOX_TOKEN }}
    template: debian-13
    ttl: 2h
- run: tb ssh -- uname -a   # with sshpass on the runner or an SSH key, see action/README.md
  env:
    TOSSBOX_TOKEN: ${{ secrets.TOSSBOX_TOKEN }}   # the action doesn't export the token by default (export-env)
```

## Development

```bash
nix-shell                     # go, node, postgres
cd web && npm ci && npm run build && cd ..   # builds the UI into internal/webui/dist
go run ./cmd/tossbox
go test ./...
```

The integration tests need PostgreSQL: set `TOSSBOX_TEST_DATABASE_URL=postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable` (the tests create and drop their own databases).

Layout:

```
cmd/tossbox          main
cmd/tb               command-line client (internal/tbcli)
internal/api         REST handlers, auth, SSE
internal/core        application service (devices, nodes, users, templates, gRPC hooks)
internal/scheduler   quota, capacity and node selection (pure)
internal/store       PostgreSQL + migrations
internal/grpcserver  agent enrollment and control stream
internal/gateway     TCP / HTTP / HTTPS forwarding, ACME
internal/catalog     template loader
internal/pki         dashboard CA
internal/guac        Guacamole JSON auth
internal/secrets     encryption, passwords, tokens
internal/webui       embedded UI (built from web/)
web/                 React UI
action/              GitHub Action (creates and deletes a device per job)
```

## License

MIT
