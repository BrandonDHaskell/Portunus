# Portunus — Server Setup

Get the Portunus server running on a Debian-based Linux machine (desktop dev box or Raspberry Pi 5).

**Last updated:** December 2, 2026

---

## Prerequisites at a glance

Before starting, confirm the following are installed or available. Each is covered in detail in the sections that follow.

| Dependency | Minimum version | Purpose | Install section |
|---|---|---|---|
| Go | 1.24+ | Build and run the server | [Install Go](#install-go) |
| Task | 3.x | Task runner (build, test, lint commands) | [Install Task](#install-task) |
| protoc | 3.21+ | Regenerate protobuf code (only if `.proto` files change) | [Protobuf tooling](#protobuf-tooling-optional) |
| protoc-gen-go / protoc-gen-go-grpc | pinned in `server/go.mod` | Go code generation from `.proto` | [Protobuf tooling](#protobuf-tooling-optional) |
| openssl | 1.1.1+ | Generate TLS certificates | [TLS certificate setup](#tls-certificate-setup) |
| Git | any | Clone the repository | Usually pre-installed on Debian |

The server uses **modernc.org/sqlite** (a pure-Go SQLite implementation), so there is no system-level SQLite library dependency. No C compiler or CGo is required.

---

## Install Go

The server requires Go 1.26 or newer (`go.mod`). Use the latest patch release: release binaries are built on your machine, so standard-library security fixes only reach the Pi when your Go is current. The version in Debian's default apt repositories is typically outdated, so install from the official tarball.

Check if Go is already installed and at the right version:

```bash
go version
```

If missing or below 1.26, install from the official release:

```bash
# Download the latest release (check https://go.dev/dl/)
wget https://go.dev/dl/go1.27.4.linux-amd64.tar.gz

# For Raspberry Pi 5 (arm64):
# wget https://go.dev/dl/go1.27.4.linux-arm64.tar.gz

# Remove any prior install and extract
sudo rm -rf /usr/local/go
sudo tar -C /usr/local -xzf go1.27.4.linux-amd64.tar.gz

# Add to PATH (append to ~/.bashrc or ~/.profile for persistence)
export PATH=$PATH:/usr/local/go/bin
export PATH=$PATH:$(go env GOPATH)/bin

# Verify
go version
```

Ensure the `export PATH` lines are in your shell profile so they persist across sessions.

---

## Install Task

[Task](https://taskfile.dev) is used as the project's build/test runner. The `Taskfile.yml` in the repo root defines all build, test, lint, and CI commands.

```bash
go install github.com/go-task/task/v3/cmd/task@latest
```

Verify it's on your PATH:

```bash
task --version
```

If `task` is not found, confirm `$(go env GOPATH)/bin` is in your PATH (see the Go install step above).

---

## Clone and build

```bash
git clone https://github.com/BrandonDHaskell/Portunus.git
cd Portunus

# Run tests first to confirm the toolchain is working
task test:server

# Build the binary
task build:server
```

The compiled binary is written to `server/bin/portunus-server`.

**IDE:** open `server/` (the Go module root) in IntelliJ IDEA Ultimate with the Go
plugin, GoLand, or VS Code with the Go extension. CLion does not support Go.

---

## Configuration

The server is configured entirely through environment variables. No config file is required. All variables have sensible defaults for local development.

### Required for production

| Variable | Description | Example |
|---|---|---|
| `PORTUNUS_ENV` | `local`, `ci`, or `prod`. Local mode seeds the database with a default module and door on startup. Prod mode skips seeding. | `prod` |
| `PORTUNUS_HMAC_SECRET` | Pre-shared key for HMAC-SHA256 request signing. Every device endpoint POST must include a valid `X-Portunus-Sig` header computed with this secret. Must match `hmac_secret` in every module's NVS. Generate with `openssl rand -hex 32`. In `prod`, at least 32 characters and different from `PORTUNUS_CREDENTIAL_HASH_SECRET`, or startup fails. | `a3f1...` (64 hex chars) |
| `PORTUNUS_CREDENTIAL_HASH_SECRET` | HMAC key used to hash credential IDs before storage. Prevents rainbow-table attacks against a stolen database. Generate with `openssl rand -hex 32`. Required in prod — server refuses to start without it, or with fewer than 32 characters. | `c9d4...` (64 hex chars) |
| `PORTUNUS_TIMEZONE` | The site's time zone, an IANA name: door grant schedules are read in it. Required in prod; local and ci default to UTC. The zone database is built into the server, so the host needs no `tzdata`. | `America/Los_Angeles` |
| `PORTUNUS_TLS_CERT_FILE` | Path to the PEM-encoded server certificate. | `./certs/server.pem` |
| `PORTUNUS_TLS_KEY_FILE` | Path to the PEM-encoded server private key. | `./certs/server.key` |

### Optional

| Variable | Default | Description |
|---|---|---|
| `PORTUNUS_HTTP_ADDR` | `:8080` | Listen address for the HTTP/HTTPS server. |
| `PORTUNUS_GRPC_ADDR` | *(empty — disabled)* | Listen address for the gRPC server. Set to `:50051` to enable. |
| `PORTUNUS_DB_PATH` | `./data/portunus.db` | Path to the SQLite database file. The parent directory is created automatically. |
| `PORTUNUS_KNOWN_MODULES` | *(empty)* | Comma-separated module IDs to pre-register in local mode, for example `ac-6d0f1c73aba8` (the ID a board's firmware reports; `task firmware:module-id` prints it). Defaults to `ac-000000000001` when empty. Only used when `PORTUNUS_ENV=local`. |
| `PORTUNUS_ALLOW_ALL` | `false` | When `true`, all credentials are granted access. **Dev/testing only**; forbidden in prod, and in `ci` allowed only when both listeners are bound to loopback (`127.0.0.1` or `[::1]`). |
| `PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH` | `false` | Allow startup without `PORTUNUS_CREDENTIAL_HASH_SECRET`, hashing credentials with bare SHA-256. **Dev/testing only.** |
| `PORTUNUS_HEARTBEAT_RETENTION_DAYS` | `30` | Heartbeat records older than this are pruned automatically. Set to `0` to keep forever. |
| `PORTUNUS_PRUNE_INTERVAL_HOURS` | `6` | How often the background heartbeat pruner runs. |
| `PORTUNUS_EXPIRY_WORKER_INTERVAL_MINUTES` | `60` | How often the background credential expiry sweep runs. |
| `PORTUNUS_PENDING_TTL_DAYS` | `7` | Days a credential may wait for a door (state `created`) before it is archived. `0` disables. |
| `PORTUNUS_CREDENTIAL_ARCHIVE_AFTER_DAYS` | `7` | Days a credential stays `inactive` (hard expiry or no recent scans) before it is archived and its door grants revoked. `0` disables. |
| `PORTUNUS_ACCESS_LOG_ARCHIVE_AFTER_DAYS` | `90` | Door events older than this many days move each night from the main database to the yearly archive file. `0` keeps them all in the main database; otherwise at least `30`. |
| `PORTUNUS_AUDIT_LOG_ARCHIVE_AFTER_DAYS` | `90` | The same for audit entries. |
| `PORTUNUS_LOG_ARCHIVE_DIR` | `archive/` beside the database | Where the yearly archive files (`portunus-archive-YYYY.db`) are written. Created at startup if missing; startup fails if it is not writable. Unset with an in-memory database, which turns archiving off. |
| `PORTUNUS_MODULE_STALE_AFTER_SECONDS` | `120` | Seconds after a module's last contact before the dashboard shows it as stale. Must be at least `1`. |

### Local quick-start (minimal)

For local development with no TLS and no auth enforcement, you can run with just:

```bash
cd server
PORTUNUS_ENV=local PORTUNUS_ALLOW_ALL=true PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH=true go run ./cmd/portunus-server
```

This starts the server on `:8080` with plain HTTP, seeds a default `ac-000000000001` module, and grants all credential checks. The database is created at `./data/portunus.db`. `PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH=true` is required when no `PORTUNUS_CREDENTIAL_HASH_SECRET` is set, or startup fails; set a real secret instead when testing credential matching.

This server has no gRPC listener, so firmware cannot connect to it: the firmware only speaks gRPC over TLS. For a module, add `PORTUNUS_GRPC_ADDR=:50051` and the TLS cert and key, as in [Getting started, step 3](getting_started.md#3-start-the-server-in-local-mode).

### Production example

```bash
export PORTUNUS_ENV=prod
export PORTUNUS_HTTP_ADDR=:8443
export PORTUNUS_GRPC_ADDR=:50051
export PORTUNUS_DB_PATH=/var/lib/portunus/portunus.db
export PORTUNUS_TLS_CERT_FILE=/etc/portunus/certs/server.pem
export PORTUNUS_TLS_KEY_FILE=/etc/portunus/certs/server.key
export PORTUNUS_HMAC_SECRET=<your-64-char-hex-secret>
export PORTUNUS_CREDENTIAL_HASH_SECRET=<your-64-char-hex-secret>
export PORTUNUS_TIMEZONE=America/Los_Angeles
export PORTUNUS_HEARTBEAT_RETENTION_DAYS=90

./server/bin/portunus-server
```

When both `PORTUNUS_TLS_CERT_FILE` and `PORTUNUS_TLS_KEY_FILE` are set, the server starts in HTTPS mode automatically. When `PORTUNUS_GRPC_ADDR` is set, a gRPC listener starts on that address alongside the HTTP server, sharing the same TLS certificate.

---

## Database

The server uses SQLite via a pure-Go driver (`modernc.org/sqlite`). There is nothing to install — the driver is compiled into the binary.

On first startup, the server creates the database file at `PORTUNUS_DB_PATH` (default `./data/portunus.db`), creates the parent directory if needed, and applies all schema migrations automatically. Migrations are embedded in the binary and run inside transactions, so a failed migration is rolled back cleanly.

Database pragmas applied per-connection: `foreign_keys=ON`, `journal_mode=WAL`, `synchronous=NORMAL`, `busy_timeout=5000ms`.

All write operations are serialized through a single-goroutine worker to avoid SQLite's "database is locked" errors under concurrent access. Read operations run directly on the connection pool (pool size = 1 for SQLite safety).

### Backup

Back up the archive directory (`/var/lib/portunus/archive/` by default) as well as the database: door events and audit entries older than 90 days live there.

The database is a single file. To back up a running server, use SQLite's `.backup` command or simply copy the file while the server is stopped:

```bash
cp /var/lib/portunus/portunus.db /var/lib/portunus/backups/portunus-$(date +%Y%m%d).db
```

For online backup without stopping the server (requires the `sqlite3` CLI tool):

```bash
sqlite3 /var/lib/portunus/portunus.db ".backup '/var/lib/portunus/backups/portunus-$(date +%Y%m%d).db'"
```

---

## TLS certificate setup

Production deployments should always use TLS. The repo includes a script that generates a private Certificate Authority and a server certificate signed by that CA. The CA certificate is then embedded into the ESP32 firmware for certificate pinning.

```bash
# From the repo root:
task certs:generate -- --ip 192.168.1.100 --san DNS:localhost --san IP:127.0.0.1

# Or with a DNS name:
task certs:generate -- --ip 192.168.1.100 --dns portunus.local --san DNS:localhost --san IP:127.0.0.1
```

The server certificate covers only the names you pass. `--ip` is the address modules and other hosts use; the two `--san` entries let `curl --cacert certs/ca.pem https://localhost:8443/...` verify when you run the examples in this guide on the server itself. Leave them out if you never call the server through `localhost`.

This creates the following files in `certs/`:

| File | Purpose | Keep secret? |
|---|---|---|
| `ca.key` | CA private key | **Yes** — only needed to sign new server certs |
| `ca.pem` | CA certificate | No — embedded in firmware for pinning |
| `server.key` | Server private key | **Yes** — used by `PORTUNUS_TLS_KEY_FILE` |
| `server.pem` | Server certificate | No — used by `PORTUNUS_TLS_CERT_FILE` |

The script also copies `ca.pem` to `access_module/certs/ca_cert.pem` so the firmware build can embed it automatically.

To verify the certificate chain:

```bash
task certs:verify
```

For production on the Raspberry Pi, the server certificate and key go in `/etc/portunus/certs/`, and `PORTUNUS_TLS_CERT_FILE` / `PORTUNUS_TLS_KEY_FILE` point at them. Keep these points in mind:

- **The SAN must cover every address clients use.** That means the server's LAN IP for the modules and browsers. Add `localhost` / `127.0.0.1` too if you reach the admin UI through an SSH tunnel. A cert issued for the wrong IP still lets the server start, but browsers reject it and modules fail the TLS handshake. Check a cert with `openssl x509 -in certs/server.pem -noout -ext subjectAltName`.
- **The key must be readable by the `portunus` service user.** A `root`-owned `600` key causes a restart loop, with `TLS cert load error: open /etc/portunus/certs/server.key: permission denied` in the journal. Install it as `root:portunus 640`. The server can then read its key but cannot modify or replace it.
- **Install the cert after the `portunus` user exists**, so the group ownership can be set. The install commands are in [Running as a systemd service](#running-as-a-systemd-service), right after the user is created.
- **The cert is generated on your dev machine**, and `certs/` is gitignored. Copy `server.pem` and `server.key` to the Pi first (e.g. `scp certs/server.pem certs/server.key <user>@<pi>:/tmp/`). `ca.key` never needs to leave the dev machine.
- **Changing the server IP or renewing the cert does not require a new CA.** See the next section.

### Reissuing the server certificate without rotating the CA

Every flashed module pins the CA, so a new CA means reflashing all of them. When only the server certificate needs to change (new IP, new DNS name, approaching expiry), sign a new one with the existing `certs/ca.key`. Modules keep working because the CA is unchanged.

```bash
# From the repo root. Add --san entries for every other address clients use,
# e.g. localhost/127.0.0.1 if you reach the admin UI through an SSH tunnel.
task certs:generate -- --sign-only --ip 10.0.0.57 --san DNS:localhost --san IP:127.0.0.1
```

The script verifies the chain and the IP before touching `certs/`, and keeps the previous pair as `server.{pem,key}.<timestamp>`. Once a CA exists, `task certs:generate` refuses to run without either `--sign-only` or `--new-ca`, so the CA cannot be replaced by accident. `--new-ca` moves the old material to `certs/backup-<timestamp>/` and is only for a deliberate rotation, after which every module must be reflashed.

Copy `certs/server.key` and `certs/server.pem` to the Pi, install them with the same commands and ownership as in [Running as a systemd service](#running-as-a-systemd-service), and restart with `sudo systemctl restart portunus-server`. Back up the old pair on the Pi first if you may need to roll back.

To browse the admin UI without a certificate warning, import `certs/ca.pem` into the browser as a trusted authority (Firefox: Settings > Privacy & Security > Certificates > View Certificates > Authorities > Import; Chrome on Linux: `certutil -d sql:$HOME/.pki/nssdb -A -t "C,," -n "Portunus CA" -i certs/ca.pem`).

---

## Protobuf tooling (optional)

Protobuf code generation is only needed if you modify `proto/portunus/v1/portunus.proto`. The generated Go and Nanopb files are committed to the repo, so most users can skip this section entirely.

If you do need to regenerate:

```bash
# Install protoc (the protobuf compiler). It must match the version recorded
# in the committed stubs (Debian trixie and Ubuntu 24.04 both ship 3.21.12);
# proto_gen.py refuses a mismatch.
sudo apt install -y protobuf-compiler

# Regenerate both Go and Nanopb stubs
task proto:gen

# Or Go only / Nanopb only
task proto:gen:go
task proto:gen:nanopb

# CI check: regenerate and fail if output differs from committed files
task proto:check
```

Nothing else needs installing for Go: `protoc-gen-go` and `protoc-gen-go-grpc` are `tool` directives in `server/go.mod`, and `proto_gen.py` builds them from there with the Go toolchain `go.mod` names (Go downloads it if needed). The toolchain is pinned because the plugins format their output with the Go that built them, and that layout changes between Go releases.

The Nanopb generator (`nanopb_generator`, from `pip install nanopb` at the version pinned in `.github/workflows/ci.yml`) must also be installed for ESP32 stub generation. The ESP-IDF venv is the usual place for it.

---

## Running as a systemd service

For production deployments on the Raspberry Pi (or any Debian server), run Portunus as a systemd service so it starts on boot and restarts on failure.

Create the service file:

```bash
sudo tee /etc/systemd/system/portunus-server.service > /dev/null << 'EOF'
[Unit]
Description=Portunus Access Control Server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=portunus
Group=portunus
WorkingDirectory=/opt/portunus

ExecStart=/opt/portunus/bin/portunus-server
Restart=on-failure
RestartSec=5

# Environment — override these in an environment file for production
EnvironmentFile=/etc/portunus/portunus.env

# Hardening: the server only needs to read its config and certs, write
# /var/lib/portunus, and accept TCP on unprivileged ports.
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/portunus
PrivateTmp=true
PrivateDevices=true
PrivateUsers=true
UMask=0077
# No capabilities: the listen ports (8443, 50051) are above 1024.
CapabilityBoundingSet=
AmbientCapabilities=
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
RestrictNamespaces=true
RestrictRealtime=true
RestrictSUIDSGID=true
LockPersonality=true
MemoryDenyWriteExecute=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectKernelLogs=true
ProtectControlGroups=true
ProtectClock=true
ProtectHostname=true
ProtectProc=invisible
ProcSubset=pid
RemoveIPC=true
DevicePolicy=closed
SystemCallArchitectures=native
SystemCallFilter=@system-service
SystemCallFilter=~@privileged @resources
SystemCallErrorNumber=EPERM

[Install]
WantedBy=multi-user.target
EOF
```

Create the service user and directories:

```bash
# Create a system user with no login shell
sudo useradd --system --no-create-home --shell /usr/sbin/nologin portunus

# Create data and config directories
sudo mkdir -p /opt/portunus/bin
sudo mkdir -p /var/lib/portunus
sudo mkdir -p /etc/portunus/certs

# Copy the binary
sudo cp server/bin/portunus-server /opt/portunus/bin/
sudo chmod 755 /opt/portunus/bin/portunus-server

# Set ownership
sudo chown -R portunus:portunus /var/lib/portunus
```

Install the TLS certificate and key (copied to `/tmp` on the Pi as described in [TLS certificate setup](#tls-certificate-setup)). The key is group-readable by `portunus` so the service can load it:

```bash
sudo install -o root -g portunus -m 640 /tmp/server.key /etc/portunus/certs/server.key
sudo install -o root -g root     -m 644 /tmp/server.pem /etc/portunus/certs/server.pem
rm /tmp/server.key /tmp/server.pem

# Confirm the service user can read the key
sudo -u portunus head -c0 /etc/portunus/certs/server.key && echo readable
```

Create the environment file (`/etc/portunus/portunus.env`):

```bash
sudo tee /etc/portunus/portunus.env > /dev/null << 'EOF'
PORTUNUS_ENV=prod
PORTUNUS_HTTP_ADDR=:8443
PORTUNUS_GRPC_ADDR=:50051
PORTUNUS_DB_PATH=/var/lib/portunus/portunus.db
PORTUNUS_TLS_CERT_FILE=/etc/portunus/certs/server.pem
PORTUNUS_TLS_KEY_FILE=/etc/portunus/certs/server.key
PORTUNUS_HMAC_SECRET=<your-secret-here>
PORTUNUS_CREDENTIAL_HASH_SECRET=<your-credential-hash-secret-here>
PORTUNUS_TIMEZONE=America/Los_Angeles
PORTUNUS_HEARTBEAT_RETENTION_DAYS=90
EOF

# Restrict permissions on the env file (it contains secrets)
sudo chmod 600 /etc/portunus/portunus.env
sudo chown portunus:portunus /etc/portunus/portunus.env
```

Enable and start:

```bash
sudo systemctl daemon-reload
sudo systemctl enable portunus-server
sudo systemctl start portunus-server

# Check status
sudo systemctl status portunus-server

# Follow logs
sudo journalctl -u portunus-server -f
```

Check the sandbox. The unit above scores about 1.1 ("OK"); the minimal unit it
replaced scored 8.3 ("EXPOSED"):

```bash
systemd-analyze security portunus-server
```

If the service fails to start after a hardening change, the journal names the
cause; a syscall the filter blocks shows up as an `EPERM` error from the
server rather than a crash.

### Firewall: one conduit per port

Treat each listener as its own conduit and only accept it from the network
that needs it: modules reach gRPC (`50051`), operators reach the admin UI and
REST API on HTTPS (`8443`). Debian uses nftables. This drop-in table only
removes traffic to the two Portunus ports from anywhere else, so it does not
change any other rule on the host. Replace the two subnets with yours:

```bash
sudo mkdir -p /etc/nftables.d
sudo tee /etc/nftables.d/portunus.nft > /dev/null << 'EOF'
define DEVICE_NET = 10.0.10.0/24   # access modules (Wi-Fi / VLAN)
define MGMT_NET   = 10.0.0.0/24    # operator workstations

table inet portunus {
    chain input {
        type filter hook input priority filter; policy accept;
        tcp dport 50051 ip saddr != $DEVICE_NET drop
        tcp dport 8443  ip saddr != $MGMT_NET   drop
        # The modules and the admin UI are IPv4-only today.
        meta nfproto ipv6 tcp dport { 50051, 8443 } drop
    }
}
EOF
sudo nft -c -f /etc/nftables.d/portunus.nft   # syntax check
sudo nft -f /etc/nftables.d/portunus.nft
```

To load it at boot, add `include "/etc/nftables.d/*.nft"` to
`/etc/nftables.conf` and `sudo systemctl enable nftables`. Check from a host
on each network that only its port answers. The device HTTP endpoints share
the admin port today, so a module using HTTP instead of gRPC would need
`8443` from `DEVICE_NET` as well; current firmware is gRPC-only.

---

## Verifying the server

Once the server is running, verify it responds correctly.

### Health check (heartbeat endpoint)

Without HMAC enforcement (local mode):

```bash
curl -s -X POST http://localhost:8080/v1/heartbeat \
  -H "Content-Type: application/json" \
  -d '{"module_id": "ac-000000000001", "firmware_version": "test", "uptime_s": 0}' | jq .
```

Expected response:

```json
{
  "ok": true,
  "known": true,
  "module_id": "ac-000000000001",
  "server_time": "2026-03-26T..."
}
```

With HMAC enforcement (production):

```bash
BODY='{"module_id":"ac-000000000001","firmware_version":"test","uptime_s":0}'
SIG=$(echo -n "$BODY" | openssl dgst -sha256 -hmac "$PORTUNUS_HMAC_SECRET" | awk '{print $2}')

curl -s -X POST https://localhost:8443/v1/heartbeat \
  --cacert certs/ca.pem \
  -H "Content-Type: application/json" \
  -H "X-Portunus-Sig: $SIG" \
  -d "$BODY" | jq .
```

### Admin API

The admin API uses session-cookie authentication. Before you can log in, you need the bootstrap password the server generated on first start.

#### First-run admin credentials

On the very first startup, if no admin account exists, the server creates one with a randomly generated password.

With an on-disk database (any real deployment), the password is **not** logged. It is written to `initial-admin-password.txt` in the same directory as `PORTUNUS_DB_PATH`, mode `600`, owned by the service user. For the systemd setup above:

```bash
sudo cat /var/lib/portunus/initial-admin-password.txt
```

The server removes the file itself once `admin` changes that password (the change is forced at first sign-in). If removal fails it logs a warning; then delete the file by hand.

With an in-memory database, or if the file cannot be written, the server prints the password to the log instead:

```
━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
FIRST RUN — initial admin account created
  username: admin
  password: <randomly generated>
  You will be required to change this password on first login.
━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
```

In that fallback case, copy the password before it scrolls away. Under systemd, retrieve it from the journal:

```bash
sudo journalctl -u portunus-server | grep -A4 "FIRST RUN"
```

The account has `must_change_pw` set, which means the server will reject every admin request — including all admin UI pages — until you change the password. See [Change the bootstrap password](#change-the-bootstrap-password) below.

Log in and save the session cookie:

```bash
curl -s -c /tmp/portunus-cookies.txt \
  -X POST https://localhost:8443/admin/v1/login \
  --cacert certs/ca.pem \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "<password from server output>"}' | jq .
```

Enroll a card (using the saved cookie), then grant it a door. The server hashes the UID; you never send a hash, and it never returns one. Portunus stores no personal data: give the returned `credential_id` to the system that knows who holds the card.

```bash
# 1. Enroll the card by its UID (colon-separated hex, as the reader reports
#    it); note the "credential_id" in the response. Both limits are optional:
#    inactivity_limit_days (no default) and expires_at (RFC 3339).
curl -s -b /tmp/portunus-cookies.txt \
  -X POST https://localhost:8443/admin/v1/credentials \
  --cacert certs/ca.pem \
  -H "Content-Type: application/json" \
  -d '{"card_uid": "04:A3:2B:1C", "inactivity_limit_days": 90}' | jq .

# 2. Allow that credential through a door (every module on it). Its first
#    door moves it from created to pending_permission_assignment; its first
#    successful scan makes it active.
curl -s -b /tmp/portunus-cookies.txt \
  -X POST https://localhost:8443/admin/v1/doors/door_main/grants \
  --cacert certs/ca.pem \
  -H "Content-Type: application/json" \
  -d '{"credential_id": "<credential-id>"}' | jq .
```

Add `"schedule"` to the grant to limit it to days and times (see [API: grants](api.md#post-adminv1doorsdoor_idgrants)); the console edits it with **Schedule** on the grant. The admin UI enrolls under **Credentials → + Enroll Card** and grants on the credential's or the door's page. A card enrolled at a PEU arrives with a copy of its sponsor's doors, or waits for a door (**Credentials → Waiting for a door**) if the sponsor holds none.

List modules:

```bash
curl -s -b /tmp/portunus-cookies.txt \
  https://localhost:8443/admin/v1/modules \
  --cacert certs/ca.pem | jq .
```

Log out:

```bash
curl -s -b /tmp/portunus-cookies.txt \
  -X POST https://localhost:8443/admin/v1/logout \
  --cacert certs/ca.pem | jq .
```

For plain HTTP local mode, omit `--cacert certs/ca.pem` and replace `https://localhost:8443` with `http://localhost:8080`.

#### Change the bootstrap password

This step is required before any other admin operation will work. The server enforces it — requests will return `403` until the password is changed.

Via the admin web UI (simplest):

```
http://localhost:8080/admin/ui/change-password       # dev
https://<server-ip>:8443/admin/ui/change-password    # production, from another LAN host
```

In production the session cookie carries the `Secure` flag, so the admin UI only works over `https://`.

Or via the API:

```bash
curl -s -b /tmp/portunus-cookies.txt \
  -X POST https://localhost:8443/admin/v1/change-password \
  --cacert certs/ca.pem \
  -H "Content-Type: application/json" \
  -d '{"current_password": "<bootstrap password>", "new_password": "<your new password>"}' | jq .
```

Once the password is changed, `must_change_pw` is cleared and the admin API and UI are fully accessible.

#### Recover a locked-out account

If one admin forgets their password, another admin with `admin_user.reset_password` (held by the `admin` role) resets it from the account's page in the admin UI (**Reset password**). The temporary password is shown once; the account's sessions end and it must choose a new password at sign-in. You cannot reset your own account this way (use Change Password), nor one holding permissions you do not.

If no admin can sign in, reset an account on the server host with the break-glass command. Run it as the `portunus` user, against the database the server uses, **with the server stopped**: it refuses while the server holds the database's lock (`portunus.db.lock`), so the two never write at once. Doors deny every card while the server is down, so keep the stop short:

```bash
sudo systemctl stop portunus-server
sudo -u portunus /opt/portunus/bin/portunus-server admin reset-password \
  --db /var/lib/portunus/portunus.db \
  --username admin \
  --out /var/lib/portunus/admin-reset.txt
sudo systemctl start portunus-server
sudo cat /var/lib/portunus/admin-reset.txt
# Delete it once the password has been changed
sudo rm /var/lib/portunus/admin-reset.txt
```

- `--db` must name the existing database. The command never creates a database or its directory, and refuses a database whose schema is not exactly what the binary expects: after an upgrade, start the server once so it applies its migrations, then retry.
- `--out` must not exist; it is created readable only by the `portunus` user (`0600`). The password is written there and never printed, so it stays out of terminal scrollback and logs.
- `--enable` also restores the account if it was archived and clears an account expiry that has passed.
- The account must choose a new password at its next sign-in, and every session it had is ended. The reset appears in the audit log as a host command, with the OS user and host, never the password.

#### Restore archived log records, and compact the database

Door events and audit entries older than their archive threshold (90 days by default) live in `/var/lib/portunus/archive/portunus-archive-YYYY.db`. To bring some back into the console, restore them with the server stopped:

```bash
sudo systemctl stop portunus-server
sudo -u portunus /opt/portunus/bin/portunus-server archive restore \
  --db /var/lib/portunus/portunus.db \
  --archive /var/lib/portunus/archive/portunus-archive-2025.db \
  --from 2025-06-01 --to 2025-06-30 [--table access_events|audit_log]
sudo systemctl start portunus-server
```

The command copies the chosen days back under their original keys, checks they match the archive, and keeps the archive's copy; it is audited as `log.restore`. Neither file is created or migrated. **A restored record still older than its threshold moves back to the archive at the next nightly run**: raise the threshold (or set it to `0`) before restoring if the records must stay, and put it back afterwards.

Archiving frees space inside the database file but does not shrink it. To give the space back, stop the server, back up, and run `portunus-server admin compact --db /var/lib/portunus/portunus.db` as the `portunus` user (or `task db:compact DB=...` on a development machine). It needs free disk about the size of the database.

See [docs/api.md](api.md) for the full endpoint reference.

---

## Register an access module

Before an ESP32 module can receive access decisions from the server, it must be commissioned. A module that has not been commissioned is `discovered`: its access requests are denied with `unknown_module` and its heartbeats are answered with `"known": false`.

Commissioning is permanent. An access control unit is bound to one door and a PEU to a location, and neither the door nor the type can change afterwards: credentials are granted doors, so moving a module would move who can open which door. To replace hardware, revoke the old module (permanent; its ID is never reused) and commission the new one on the same door. The door's grants are untouched.

### Local mode — automatic

When `PORTUNUS_ENV=local`, the server auto-seeds a module with `module_id: ac-000000000001` on startup, or the comma-separated IDs in `PORTUNUS_KNOWN_MODULES`, already commissioned on `door_main`. That is for API and curl testing: real firmware reports its chip-derived ID (`ac-` or `pm-` for its variant plus a hash of its factory MAC, printed in its boot log and by `task firmware:module-id`). Put that ID in `PORTUNUS_KNOWN_MODULES` to have it pre-seeded, or commission it from the admin UI after its first heartbeat.

### Production mode — commission after first contact

In production, every module is commissioned by an admin. Flash the module and let it send one heartbeat: it then appears in the module list as `discovered`, under the ID derived from its firmware variant and its chip's factory MAC (`ac-6d0f1c73aba8` in the examples below; the boot log prints it as `Module ID: ac-…`, and `task firmware:module-id` reads it from a connected board). The prefix is the module's type: `ac-` an access control unit, `pm-` a PEU. Only IDs of that form can be commissioned (`invalid_module_id` otherwise), so a module still running firmware with a configured ID must be updated first. Commission it from its page in the admin UI (**Modules**), or log in (see [First-run admin credentials](#first-run-admin-credentials) above) and:

```bash
curl -s -b /tmp/portunus-cookies.txt \
  -X POST https://localhost:8443/admin/v1/modules/ac-6d0f1c73aba8/commission \
  --cacert certs/ca.pem \
  -H "Content-Type: application/json" \
  -d '{
    "door_id": "door_main",
    "display_name": "Main entrance"
  }' | jq .
```

| Field | Description |
|---|---|
| `module_type` | Optional: the ID's prefix already sets it (`ac-` is `access_control_unit`, `pm-` is `provisioning_enrollment_unit`). When sent it must match, or the request fails with `module_type_mismatch` |
| `door_id` | The door an access control unit opens; must exist and be in service. Not allowed for a PEU |
| `location` | Where a PEU is (required for one) |
| `display_name` | Human-readable label shown in the admin UI; editable later with `POST /admin/v1/modules/{module_id}/details` |

Expected response (200):

```json
{
  "ok": true,
  "module": {
    "module_id": "ac-6d0f1c73aba8",
    "door_id": "door_main",
    "display_name": "Main entrance",
    "enabled": true,
    "commissioned": true,
    "commissioned_at": "2026-04-28T..."
  }
}
```

Once registered, the module's heartbeats will show `"known": true` and access requests will be evaluated against the credential policy.

To confirm a module is commissioned, list all modules:

```bash
curl -s -b /tmp/portunus-cookies.txt \
  https://localhost:8443/admin/v1/modules \
  --cacert certs/ca.pem | jq .
```

For plain HTTP local mode, omit `--cacert certs/ca.pem` and replace `https://localhost:8443` with `http://localhost:8080`.

---

## Dev vs. production differences

| Concern | Local | Production |
|---|---|---|
| `PORTUNUS_ENV` | `local` | `prod` |
| TLS | Optional (plain HTTP on `:8080`) | Required (`PORTUNUS_TLS_CERT_FILE` + `PORTUNUS_TLS_KEY_FILE`) |
| HMAC signing | Optional (can omit `PORTUNUS_HMAC_SECRET`) | Required — rejects unsigned device requests with 401 |
| Credential hash secret | Optional (can omit `PORTUNUS_CREDENTIAL_HASH_SECRET`) | Required — server refuses to start without it |
| Admin API auth | Session-cookie auth always active; bootstrap account created on first start | Session-cookie auth; change bootstrap password on first login (`must_change_pw` enforced) |
| Database seeding | Auto-seeds a default door and module(s) on startup | No seeding — all entities created via admin API |
| `PORTUNUS_ALLOW_ALL` | Useful for testing (grants all credentials) | Must be `false` or unset |
| Database path | `./data/portunus.db` (relative to working dir) | `/var/lib/portunus/portunus.db` (absolute, owned by service user) |
| Process management | `go run` or `./bin/portunus-server` in a terminal | systemd service with auto-restart |
| Logging | Visible in terminal stdout | `journalctl -u portunus-server` |

---

## Available task commands

All server-related commands from the project `Taskfile.yml`:

| Command | Description |
|---|---|
| `task build:server` | Build the server binary to `server/bin/portunus-server` |
| `task test:server` | Run all server tests |
| `task test:server:verbose` | Run tests with verbose output |
| `task test:server:race` | Run tests with Go's race detector |
| `task test:server:coverage` | Run tests with coverage report |
| `task test:server:service` | Run service-layer tests only |
| `task test:server:http` | Run HTTP handler tests only |
| `task test:server:store` | Run SQLite store tests only |
| `task vet:server` | Run `go vet` static analysis |
| `task fmt:server` | Check formatting (fails if unformatted) |
| `task fmt:server:fix` | Auto-format with `gofmt` |
| `task lint:server` | Run `golangci-lint` (requires separate install) |
| `task clean:server` | Remove build artifacts |
| `task ci:server` | Full CI check: vet + format + test with race detector |
| `task certs:generate` | Generate TLS certificates |
| `task certs:verify` | Verify the certificate chain |
| `task proto:gen` | Regenerate all protobuf code |
| `task proto:check` | Verify generated code is up to date (CI) |

---

## Troubleshooting

**"go: command not found" after install** — The Go binary is at `/usr/local/go/bin/go`. Confirm your shell profile exports `PATH=$PATH:/usr/local/go/bin`. Open a new terminal or run `source ~/.bashrc`.

**"task: command not found"** — Task installs to `$(go env GOPATH)/bin` (usually `~/go/bin`). Confirm that directory is in your PATH.

**"database is locked" errors** — Should not occur in normal operation because the server serializes writes through a single worker goroutine. If you see this, check for external tools (e.g. `sqlite3` CLI) holding a lock on the database file.

**"missing_signature" (HTTP 401) on device requests**: `PORTUNUS_HMAC_SECRET` is set on the server but the device is not sending the `X-Portunus-Sig` header, or the secrets don't match. Verify the module's NVS `hmac_secret` matches the server's `PORTUNUS_HMAC_SECRET` exactly (compare SHA-256 fingerprints, never the values).

**"unknown_module" in access responses** — The module is not commissioned (or was revoked, which is permanent). In local mode, `PORTUNUS_KNOWN_MODULES` or the default `ac-000000000001` seeding handles this automatically. In production, commission the discovered module: `POST /admin/v1/modules/{module_id}/commission` or its page in the admin UI.

**Server starts but ESP32 can't connect**: verify the server's listen address is `0.0.0.0` (or `:port` which listens on all interfaces), not `127.0.0.1`. Check that the firewall allows the port from the module's network: `sudo nft list table inet portunus` (see [Firewall: one conduit per port](#firewall-one-conduit-per-port)).

**`TLS cert load error: open /etc/portunus/certs/server.key: permission denied`** (service restart loop): the key is not readable by the `portunus` user. Fix with `sudo chown root:portunus /etc/portunus/certs/server.key && sudo chmod 640 /etc/portunus/certs/server.key`, then restart. See [TLS certificate setup](#tls-certificate-setup).

**Browser rejects the certificate for the server's IP** (`SSL_ERROR_BAD_CERT_DOMAIN`, `ERR_CERT_COMMON_NAME_INVALID`): the server cert's SAN does not include the address you are browsing to. Check with `openssl x509 -in /etc/portunus/certs/server.pem -noout -ext subjectAltName`, and reissue it with the existing CA (see [Reissuing the server certificate without rotating the CA](#reissuing-the-server-certificate-without-rotating-the-ca)).

**gRPC not working**: gRPC is disabled by default. Set `PORTUNUS_GRPC_ADDR=:50051` to enable it. gRPC uses the same TLS cert as the HTTP server, so `PORTUNUS_TLS_CERT_FILE` and `PORTUNUS_TLS_KEY_FILE` must be set. Current firmware always uses gRPC; check the module's NVS `grpc_port` matches.