# Portunus

**LAN-first door access control system** — ESP32 access modules communicate with a Go server to manage RFID-based door access for makerspaces, workshops, and small offices.

Named after the Roman god of keys and doors.

---

## How it works

```
 ┌────────────────┐                               ┌──────────────────────┐
 │  Credential    │                               │  Admin Web UI / curl │
 │  tap           │                               │                      │
 └───────┬────────┘                               └──────────┬───────────┘
         │                                                   │ session cookie
         ▼                                                   ▼
 ┌──────────────────┐  protobuf + TLS + HMAC  ┌──────────────────────────┐
 │  Access Module   │◄───────────────────────►│     Portunus Server      │
 │    (ESP32)       │                         │         (Go)             │
 │                  │  heartbeat ──────────►  │                          │
 │  MFRC522 RFID    │  access request ──────► │  SQLite DB               │
 │  Door strike     │  ◄────── grant/deny     │  Device registry         │
 │  Reed switch     │                         │  Credential & credential     │
 │  Status LED      │                         │    policy engine         │
 │                  │                         │  Audit log               │
 └──────────────────┘                         │  Admin REST API + Web UI │
                                              └──────────────────────────┘
```

Two firmware variants are supported, selected at compile time:

- **ACCESS_POINT**: standard door control. Reads a credential, asks the server, actuates the door strike.
- **PROVISIONING_CONSOLE**: the PEU (provisioning/enrollment unit). Reads one card and sends its raw UID to the server, which hashes it and creates a credential waiting for a door; an account grants it one in the console.

ACCESS_POINT runtime flow:

1. A credential is tapped on the RFID reader at the door.
2. The access module sends the credential UID to the server over gRPC with TLS, signed with HMAC-SHA256 and carrying a one-time nonce and timestamp.
3. The server checks the module's registration, hashes the credential with HMAC-SHA256, and evaluates it against the credential and authorization policy.
4. The server returns a signed grant or deny bound to that nonce. The module verifies the signature (an unsigned or mismatched reply counts as a deny), actuates the door strike and shows LED feedback.
5. Every decision is recorded in the `access_events` table, with the credential hash, never the raw UID.

---

## Current status

**v1 MVP — functional end-to-end.** The full credential-tap-to-door-unlock loop is working on hardware, with a full credential management system and admin web UI.

### What's working

- RFID credential reading (MFRC522 via SPI) with anti-re-read debounce
- Door strike control with configurable hold timer and early re-lock on door close
- Reed switch monitoring with software debounce
- LED feedback patterns (granted, denied, credential read, system ready, error)
- ACCESS_POINT `SystemFSM` with hardware abstraction interfaces and capability-based degradation
- PROVISIONING_CONSOLE `ProvisioningFSM`: the sponsor flow (sponsor scans, credential scans, sponsor confirms) with an optional arm button to start and cancel; the server hashes both cards and enrolls the credential, or brings back a lapsed one, auditing every sponsor event
- FreeRTOS event bus (queue-backed pub/sub) for all inter-component messaging
- WiFi management with exponential-backoff reconnection
- Server communication over gRPC (HTTP/2 + TLS via nghttp2) with HMAC request signing, nonce and timestamp replay protection, and signed access decisions
- The server also accepts the same protobuf messages over HTTP/1.1 for other clients
- Go server with heartbeat ingestion, access decision engine, credential management, and admin REST API
- Admin web UI at `/admin/ui/`: a dashboard of what needs attention, access and audit logs with filters, and the lifecycle flows for credentials, doors, modules (including hardware replacement), accounts and roles
- Host-side recovery of a locked-out account (`portunus-server admin reset-password`)
- Session-cookie-based admin authentication (login, logout, change-password) with forced first-login reset
- Credentials with per-door authorization grants decide who opens which door; role-based permissions (RBAC) control what each account may do
- SQLite persistence with embedded migrations applied at startup (the server refuses a schema it does not know), serialized writes, and heartbeat pruning; records are kept, not deleted
- Credential registration with keyed HMAC-SHA256 hashing (raw UIDs never stored)
- Module commissioning, revocation, and door management via admin API
- Kconfig for build-time settings (module variant, pins, timing, security); per-device settings (WiFi, server address, HMAC secret) in NVS; the module ID comes from the firmware variant and the chip's factory MAC (`ac-` or `pm-`)
- Private CA certificate generation and firmware embedding for LAN TLS pinning
- Cross-platform Taskfile with build, test, lint, format, proto gen, cert management, and deploy

### Known limitations

- Flash encryption, secure boot and encrypted NVS are not yet enabled (the ESP32-S3 supports all three)
- MFRC522 authenticates by UID only (cloneable); acceptable for the makerspace threat model
- One HMAC secret is shared by every module; there is no per-device identity (mTLS) yet
- No offline/cached access policy when the server is unreachable: every card is denied
- No OTA firmware updates (reflash via USB required)

The [IEC 62443 gap analysis](docs/iec62443_gap_analysis.md) tracks these and the roadmap to close them.

---

## Quick start

**New to Portunus?** Start with the [Getting Started guide](docs/getting_started.md) — it walks through the full server + firmware setup in order, with dev and production paths.

### Server

Requires Go 1.26+ and [Task](https://taskfile.dev).

```bash
git clone https://github.com/BrandonDHaskell/Portunus.git
cd Portunus

# Install Task
go install github.com/go-task/task/v3/cmd/task@latest

# Run tests
task test:server

# Start the server in local mode (plain HTTP, all credentials granted, no hash secret)
cd server
PORTUNUS_ENV=local PORTUNUS_ALLOW_ALL=true PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH=true go run ./cmd/portunus-server
```

The server starts on `:8080` and seeds a default `ac-000000000001` module. Firmware cannot connect to this server (no gRPC listener); the [Getting Started guide](docs/getting_started.md) shows the variant with gRPC and TLS. Full setup guide: [docs/setup_server.md](docs/setup_server.md).

### Firmware

Requires [ESP-IDF 5.5.6](https://docs.espressif.com/projects/esp-idf/en/stable/esp32s3/get-started/).

```bash
# Source ESP-IDF environment
. ~/esp/esp-idf/export.sh

# Configure (module variant, WiFi credentials, server host, pin assignments)
task firmware:menuconfig

# Build and flash
task firmware:flash-monitor
```

Full setup guide with wiring reference: [docs/setup_firmware.md](docs/setup_firmware.md).

---

## Repository layout

```
Portunus/
├── server/                    Go server
│   ├── cmd/portunus-server/   Entry point (composition root)
│   ├── api/portunus/v1/       Generated protobuf + gRPC Go stubs
│   └── internal/
│       ├── config/            Environment variable config + profile validation
│       ├── db/                SQLite open, migrate, write worker (embedded migrations)
│       ├── httpapi/           HTTP handlers, middleware, admin API, admin web UI
│       ├── grpcapi/           gRPC handlers, interceptors (HMAC, logging)
│       ├── devicesig/         Signed access decisions (both transports)
│       ├── replay/            Nonce + timestamp replay protection
│       ├── pbconvert/         Protobuf to domain type mapping
│       ├── hmacvectors/       Loader for the shared HMAC golden vectors
│       └── portunus/
│           ├── service/       Business logic (heartbeat, access, credentials, RBAC, admin)
│           ├── store/         Store interfaces + SQLite implementations
│           ├── types/         Domain types
│           └── permissions/   RBAC permission constants
│
├── access_module/             ESP32-S3 firmware (ESP-IDF / C++)
│   ├── main/                  Composition root (selects FSM via Kconfig)
│   ├── core/
│   │   ├── system_fsm/        ACCESS_POINT state machine
│   │   └── provisioning_fsm/  PROVISIONING_CONSOLE sponsor-flow FSM
│   ├── components/
│   │   ├── portunus_interfaces/   ICredentialReader, IAccessPoint, IFeedback
│   │   ├── portunus_types/        Shared types (credential_t, events, errors)
│   │   ├── portunus_config/       Kconfig-driven constants
│   │   ├── portunus_nvs/          Device config from NVS (WiFi, server, HMAC secret); chip-derived module ID
│   │   ├── portunus_clock/        Clock injected into the FSM
│   │   └── portunus_proto/        Nanopb-generated protobuf C stubs
│   ├── drivers/
│   │   ├── reader_mfrc522/    MFRC522 SPI driver → ICredentialReader
│   │   ├── access_point_gpio/ Door strike + reed switch → IAccessPoint
│   │   ├── arm_button_gpio/   PEU arm button
│   │   └── feedback_led/      LED patterns → IFeedback
│   ├── services/
│   │   ├── event_bus/         FreeRTOS queue-backed pub/sub
│   │   ├── heartbeat_service/ Periodic health telemetry
│   │   ├── wifi_mgr/          WiFi STA management
│   │   ├── wifi_reconnect/    Exponential-backoff reconnect task
│   │   ├── net_info/          Network details for heartbeats
│   │   ├── server_comm/       Event bus ↔ server bridge (gRPC + protobuf)
│   │   └── grpc_client/       HTTP/2+TLS client via nghttp2
│   └── test/                  Unit, component/integration and hardware test tiers
│
├── proto/                     Protobuf definitions (single source of truth)
│   ├── portunus/v1/portunus.proto
│   ├── nanopb/portunus.options
│   └── testdata/hmac_vectors.txt   Golden HMAC vectors shared by server and firmware
│
├── scripts/
│   ├── generate_certs.sh      Private CA + server TLS cert generation
│   ├── proto_gen.py           Protobuf code generation (Go + Nanopb)
│   ├── assert_secure_build.sh Refuses firmware images that are not deployable
│   ├── deploy_server.sh       Server deploy to the Pi (with deploy_remote.sh)
│   ├── server_smoke.sh        Server TLS boot smoke test (task ci:server:smoke)
│   ├── stop_local_servers.sh  Stops servers left running from this checkout
│   ├── firmware_compile_db.py Compile database for firmware clang-tidy
│   └── hw_test.py             On-target hardware test runner (bench board)
│
├── docs/                      Project documentation
└── Taskfile.yml               Build, test, lint, deploy task runner
```

---

## Documentation

| Document | Description |
|---|---|
| [Getting started](docs/getting_started.md) | End-to-end setup sequence for new developers — dev and production paths |
| [Server setup](docs/setup_server.md) | Install dependencies, configure, run, and deploy the Go server |
| [Firmware setup](docs/setup_firmware.md) | Install ESP-IDF, wire hardware, configure Kconfig, build and flash |
| [CI/CD pipeline](docs/ci_cd_pipeline.md) | GitHub Actions CI, `task ci:all`, cross-compilation, deploy and rollback on the Raspberry Pi |
| [Architecture](docs/architecture.md) | System design, firmware layering, server structure, event bus, data flow |
| [Database](docs/database.md) | SQLite schema, migrations, write model, useful queries |
| [Security](docs/security.md) | Threat model, defense layers, TLS/HMAC details, hardening checklist |
| [API reference](docs/api.md) | HTTP and gRPC endpoint documentation (device + admin) |
| [Troubleshooting](docs/troubleshooting.md) | Common errors and fixes for server, firmware, connectivity, and auth |
| [IEC 62443 gap analysis](docs/iec62443_gap_analysis.md) | Security assessment against the Purdue model and IEC 62443 SL2, with the hardening roadmap |
| [Log archiving plan](docs/log_archive_plan.md) | Planned: moving old access and audit records to an archive file without losing any, plus the docs cohesion pass |
| [Credential model plan](docs/credential_model_plan.md) | Credentials, not people: the database reset, grant schedules, sponsor door copying |
| [Member lifecycle plan](docs/member_lifecycle_plan.md) | Superseded: lifecycle states, PEU sponsoring, reactivation and restore |
| [Module ID plan](docs/module_id_plan.md) | Planned: `ac-` and `pm-` module IDs derived from the module's function and chip |

---

## Hardware

| Component | Specification |
|---|---|
| Microcontroller | ESP32-S3 WROOM-1 (dual-core Xtensa LX7, WiFi, BLE) |
| RFID reader | MFRC522 (SPI, 13.56 MHz, ISO 14443A) |
| Door actuator | Electric door strike via relay/MOSFET |
| Door sensor | Magnetic reed switch |
| Status indicator | LED |
| Server | Raspberry Pi 5 (or any Debian Linux host) |

See [Firmware setup: Wiring reference](docs/setup_firmware.md#wiring-reference) for the default pin assignments and polarities.

---

## Task commands

Common commands (run from the repo root):

```bash
task test:server          # Run all server tests
task build:server         # Build server binary
task build:server:arm64   # Cross-compile for Raspberry Pi
task deploy:server        # Deploy to Pi via SSH
task firmware:build       # Build ESP32 firmware
task firmware:flash       # Flash to connected ESP32
task firmware:menuconfig  # Open Kconfig UI
task certs:generate       # Generate TLS certificates
task ci:all               # Full validation suite
task --list               # Show all available commands
```

---

## License

[GNU General Public License v3.0](LICENSE)