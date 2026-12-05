# Portunus — Architecture

System architecture for the Portunus door access control system.

**Last updated:** December 2, 2026

---

## System overview

Portunus is a LAN-first door access control system with two primary components: an ESP32-based **access module** at each door and a Go-based **server** on the local network.

```
                          Local Network
                               │
         ┌─────────────────────┼──────────────────────────┐
         │                     │                          │
    ┌────┴─────┐         ┌─────┴──────┐           ┌───────┴───────┐
    │  Access  │  proto  │  Portunus  │   JSON    │  Admin Web UI │
    │  Module  │◄───────►│   Server   │◄─────────►│   / curl      │
    │  (ESP32) │  gRPC   │   (Go)     │  + TLS    │               │
    └────┬─────┘  + HMAC └─────┬──────┘  + Session└───────────────┘
         │                     │
    ┌────┴─────┐         ┌─────┴──────┐
    │ Hardware │         │  SQLite DB │
    │ RFID     │         │ modules    │
    │ Strike   │         │ credentials    │
    │ Reed SW  │         │ heartbeats │
    │ LED      │         │ access_evts│
    └──────────┘         └────────────┘
```

The access module reads RFID cards, sends access requests to the server, and actuates the door strike based on the server's grant/deny decision. The server manages device registration, credentials (cards, never people) and their per-door grants, and maintains an audit trail. Module traffic is gRPC over TLS, authenticated with HMAC-SHA256 and protected against replay; the server signs every access decision.

---

## Access module (firmware)

### Module variants

The firmware supports two build-time variants, selected via Kconfig (`PORTUNUS_MODULE_TYPE`):

| Variant | Kconfig | FSM | Hardware |
|---|---|---|---|
| ACCESS_POINT | `CONFIG_PORTUNUS_MODULE_TYPE_ACCESS_POINT` | `SystemFSM` | RFID reader, door strike, reed switch, LED |
| PROVISIONING_CONSOLE | `CONFIG_PORTUNUS_MODULE_TYPE_PROVISIONING_CONSOLE` | `ProvisioningFSM` | RFID reader, LED (no door strike or reed switch) |

`main.cpp` branches on `CONFIG_PORTUNUS_MODULE_TYPE_*` at compile time and instantiates the appropriate FSM. All other layers (interfaces, drivers, services) are shared between both variants. The rest of this section describes the shared architecture; variant-specific behavior is called out where it differs.

### Layered architecture

The firmware follows a domain-driven layering strategy designed to separate hardware concerns from business logic. Dependencies flow strictly downward — no layer imports from a layer above it.

```
┌───────────────────────────────────────────────────────────────────┐
│                        main.cpp                                   │
│              Composition root — constructs concrete modules,      │
│              selects FSM variant, injects dependencies,           │
│              starts services                                      │
└───────────────────────┬───────────────────────────────────────────┘
                        │ constructs & injects
                        ▼
┌──────────────────────────────────┐  ┌──────────────────────────────┐
│   SystemFSM  (core/system_fsm/)  │  │ ProvisioningFSM              │
│   ACCESS_POINT variant           │  │ (core/provisioning_fsm/)     │
│   Owns card polling, unlock      │  │ PROVISIONING_CONSOLE variant │
│   timing, reed switch, feedback. │  │ Two-scan enrollment flow.    │
└──────┬──────────────┬────────────┘  └──────┬───────────────────────┘
       │              │                      │
       ▼              ▼                      ▼
  ICredential    IAccessPoint           ICredential
    Reader        (AP only)               Reader
  IFeedback      event_bus             IFeedback
  (interfaces/)  (services/)           event_bus
       │              │                      │
       ▼              ▼                      ▼
  ReaderMfrc522  AccessPointGpio        ReaderMfrc522
  FeedbackLed    (drivers/)             FeedbackLed
  (drivers/)                            (drivers/)
       │              │                      │
       ▼              ▼                      ▼
  mfrc522_hal    door_strike            mfrc522_hal
  (SPI)          reed_switch            (SPI)
                 (GPIO)
```

### Layer responsibilities

**Application (main.cpp)**: The composition root. Initializes platform services (NVS, WiFi, event bus), constructs concrete module instances, and starts independent services. At compile time it branches on `CONFIG_PORTUNUS_MODULE_TYPE_*` to instantiate either `SystemFSM` (ACCESS_POINT) or `ProvisioningFSM` (PROVISIONING_CONSOLE). After startup, `app_main` returns and FreeRTOS tasks take over.

**Core (system_fsm/ and provisioning_fsm/)**: The firmware has two FSM implementations, one per variant.

- *SystemFSM* (ACCESS_POINT): Transitions through `BOOT → INITIALIZING → OPERATIONAL → ERROR`. In the operational state it runs two FreeRTOS tasks: the FSM main loop (event processing, reed switch polling, unlock timer management) and a card polling sub-task. Programs against `ICredentialReader`, `IAccessPoint`, and `IFeedback`.

- *ProvisioningFSM* (PROVISIONING_CONSOLE): Implements the sponsor flow: `SLEEP → IDLE → ARMED` (waiting for the sponsor) `→ AWAIT_CREDENTIAL → AWAIT_CONFIRM → CAPTURE_SEND → RESULT`, driven by an optional arm button (without one it boots straight into `ARMED`). A card tap in `ARMED` puts the raw UID bytes into an `EVENT_PROVISION_REQUEST` for `server_comm` to forward; the server does the hashing. Programs against `ICredentialReader`, `IFeedback` and the arm button; no door-strike hardware is needed or used.

**Interfaces (portunus_interfaces/)**: Pure virtual C++ classes defining the contracts between the FSM and hardware. `ICredentialReader` exposes `read()` and `halt()`. `IAccessPoint` exposes `unlock()`, `lock()`, and `is_open()`. `IFeedback` exposes `indicate(feedback_type_t)`. Any pointer may be `nullptr` to indicate absent hardware; the FSM sets the corresponding capability flag to false and adapts.

**Drivers**: Concrete implementations of the interfaces. Each driver wraps a hardware-specific HAL (SPI for MFRC522, GPIO for door strike/reed switch/LED). The driver layer is the only code that calls ESP-IDF hardware APIs directly. Swapping hardware (e.g., MFRC522 → PN532, electric strike → magnetic lock) means writing a new driver that implements the same interface, with no FSM changes required.

**Services**: Infrastructure components with no hardware knowledge. The event bus provides inter-component messaging. The heartbeat service emits periodic health events. The WiFi manager handles connection and reconnection. The server comm component bridges the event bus to the Portunus server over HTTP or gRPC.

**Common (portunus_types/, portunus_config/)**: Dependency-free shared definitions. Type definitions (`credential_t`, event types, error codes, system states) and Kconfig-driven configuration constants (pin assignments, timing parameters, network settings, security settings). Every other layer can import from common; common imports from nothing.

### Event bus

All inter-component communication flows through a FreeRTOS queue-backed publish/subscribe event bus. This is the messaging backbone that decouples the FSM from services and from server communication.

The event bus uses a single dispatcher queue (MVP topology). A dedicated FreeRTOS task dequeues events and invokes matching subscriber callbacks. Callbacks execute on the dispatcher task's stack, so they must be short and non-blocking. Components that need to do blocking work (like gRPC I/O) copy the event into their own internal queue and process it on their own task.

Event types are statically defined in `components/portunus_types/include/event_types.hpp`, grouped by subsystem:

| Group | Events | Published by | Consumed by | Variant |
|---|---|---|---|---|
| System | `BOOT_COMPLETE` | FSM | — | Both |
| Credential | `CREDENTIAL_READ`, `CREDENTIAL_READ_ERROR`, `CREDENTIAL_READER_RECOVERED` | Credential poll task | SystemFSM or ProvisioningFSM, server_comm¹ | Both |
| Heartbeat | `HEARTBEAT` | Heartbeat service | server_comm | Both |
| Access | `ACCESS_GRANTED`, `ACCESS_DENIED` | server_comm | SystemFSM | AP only |
| Door state | `DOOR_OPENED`, `DOOR_CLOSED` | SystemFSM | — | AP only |
| FSM | `UNLOCK_TIMEOUT` | SystemFSM | — | AP only |
| Provisioning | `ARM_REQUESTED` | Arm button driver | ProvisioningFSM | PC only |
| Provisioning | `EVENT_PROVISION_REQUEST` | ProvisioningFSM | server_comm | PC only |
| Provisioning | `EVENT_PROVISION_SUCCESS`, `EVENT_PROVISION_FAILED` | server_comm | ProvisioningFSM | PC only |

¹ In ACCESS_POINT, `server_comm` subscribes to `CREDENTIAL_READ` to forward access requests. In PROVISIONING_CONSOLE, `server_comm` subscribes to `EVENT_PROVISION_REQUEST` instead; `ProvisioningFSM` consumes `CREDENTIAL_READ` while armed and publishes the provision request with the raw UID.

*AP = ACCESS_POINT variant. PC = PROVISIONING_CONSOLE variant.*

Events are fixed-size structs (`portunus_event_t`) copied into the queue by value — no heap allocation. The event envelope contains an ID and a union of typed payloads.

### Access request flow (card tap to door unlock)

```
Card in field
     │
     ▼
[card_poll task]  mfrc522 → read() → credential_t
     │
     ▼ EVENT_CREDENTIAL_READ (event bus)
     │
     ├──► [FSM]          indicate(CARD_READ) → LED solid on
     │
     └──► [server_comm]  encode protobuf + nonce + timestamp, sign → gRPC RequestAccess
                              │
                              ▼
                         [Portunus Server]  → replay check → Decide() → signed granted/denied
                              │
                              ▼
                         decode response, verify the decision signature
                         (missing or wrong signature = denied)
                              │
                              ▼ EVENT_ACCESS_GRANTED or EVENT_ACCESS_DENIED (event bus)
                              │
                              └──► [FSM]
                                     │
                                     ├─ granted: unlock() → start hold timer → indicate(ACCESS_GRANTED)
                                     │              │
                                     │              └─ timer expires or door opens+closes → lock()
                                     │
                                     └─ denied:  indicate(ACCESS_DENIED)
```

If the network is unavailable when a card is tapped, `server_comm` publishes `EVENT_ACCESS_DENIED` with reason `no_network` so the FSM always clears the CARD_READ feedback and shows an error indication.

### Provisioning flow (PROVISIONING_CONSOLE variant, credential enrollment)

```
[arm button]  press → EVENT_ARM_REQUESTED (event bus)
     │
     └──► [ProvisioningFSM]  IDLE → ARMED  (no arm button: boots into ARMED)
                                   │
[credential_poll task]  mfrc522 → read() → EVENT_CREDENTIAL_READ (event bus), three times:
                                   │
                   sponsor card:   ARMED → AWAIT_CREDENTIAL
                   credential card:    AWAIT_CREDENTIAL → AWAIT_CONFIRM (the sponsor's own card is ignored)
                   sponsor again:  publish EVENT_PROVISION_REQUEST (both raw UIDs)
                                   AWAIT_CONFIRM → CAPTURE_SEND (any other card: cancelled)
                                                │
                                                ▼
                                         [server_comm]
                                            sync clock if needed; encode ProvisionCredentialRequest
                                            with nonce + requested_at (nanopb), sign
                                            gRPC ProvisionCredential
                                                │
                                                ▼
                                         [Portunus Server]
                                            replay check; HashCardUID(both raw UIDs)
                                            → enroll (created), reactivate, or refuse
                                                │
                                  ┌─────────────┴─────────────┐
                          EVENT_PROVISION_SUCCESS        EVENT_PROVISION_FAILED
                                  │                           │
                        [ProvisioningFSM]  RESULT: show outcome, then IDLE (or ARMED)
```

No answer within `PORTUNUS_PROVISION_TIMEOUT_MS` counts as a failure. Each waiting step times out after `PORTUNUS_ARM_TIMEOUT_MS`, and the arm button cancels any of them. An enrolled credential is `created`: it opens nothing until an account grants it a door.

### FreeRTOS task map

| Task | Priority | Stack | Responsibility | Variant |
|---|---|---|---|---|
| `evt_dispatch` | 5 | 4 KB | Event bus dispatcher — invokes subscriber callbacks | Both |
| `fsm` | 5 | 4 KB | SystemFSM main loop: event processing, reed switch polling, unlock timer | AP |
| `credential_poll` | 4 | 4 KB | MFRC522 polling: SPI reads, publishes `CREDENTIAL_READ` events | AP |
| `peu_fsm`, `peu_poll` | 5, 4 | 4 KB each | ProvisioningFSM main loop and its credential polling | PC |
| `led_pattern` | 3 | 2 KB | LED blink patterns, non-blocking | Both |
| `heartbeat` | 3 | 3 KB | Periodic heartbeat event generation | Both |
| `wifi_reconn` | 3 | 3.5 KB | WiFi reconnect with exponential backoff | Both |
| `server_comm` | 2 | 10 KB | gRPC I/O: blocking network calls on a dedicated stack (nghttp2 needs the room) | Both |

In ACCESS_POINT the FSM tasks are `fsm` and `credential_poll`; in PROVISIONING_CONSOLE they are `peu_fsm` and `peu_poll`, and `server_comm` handles `EVENT_PROVISION_REQUEST` instead of `CREDENTIAL_READ`. In prod builds the `fsm` task is also watched by the task watchdog (`PORTUNUS_FSM_TASK_WDT`).

---

## Server

### Layered architecture

The server follows a conventional Go layered architecture: transport → service → store.

```
┌──────────────────────────────────────────────────────────────────┐
│                         cmd/main.go                              │
│  Composition root — wires stores, services, transports, starts   │
│  listeners, handles graceful shutdown                            │
└───────┬───────────────────────────────┬──────────────────────────┘
        │                               │
        ▼                               ▼
  ┌────────────┐                  ┌────────────┐
  │  httpapi   │                  │  grpcapi   │
  │            │                  │            │
  │ POST /v1/* │                  │ gRPC RPCs  │
  │ /admin/v1/*│                  │ (protobuf) │
  │ (JSON +    │                  │            │
  │  protobuf) │                  │            │
  └─────┬──────┘                  └──────┬─────┘
        │  middleware:                   │  interceptors:
        │  logging, HMAC + replay,       │  logging, HMAC + replay
        │  admin session cookie, RBAC    │
        │                                │
        └──────────┬─────────────────────┘
                   │ domain types
                   ▼
        ┌─────────────────────┐
        │   Service layer     │
        │                     │
        │ HeartbeatService    │    records telemetry, checks device registry
        │ AccessService       │    evaluates credential against policy, records audit event
        │ ProvisionService    │    PEU sponsor flow: enroll a new card
        │ AdminService        │    module and door lifecycle (nothing is deleted)
        │ AuthService         │    session-based admin authentication
        │ AdminUserService    │    accounts and role assignment
        │ RoleService         │    role and permission management
        │ CredentialService │    credential lifecycle (enroll, disable, archive)
        │ DoorGrantService │ per-credential per-door authorization grants
        │ DashboardService    │    read-only: what needs attention now
        │ AccessLogService    │    read-only: door decisions, filtered and paged
        │ AuditLogService     │    read-only: console and system actions
        │ DeviceRegistry      │    IsKnown() / NoteSeen() for module identity
        │ DeviceAuthMonitor   │    per-module count of failed request signatures
        │ HeartbeatPruner     │    background goroutine, retention-based cleanup
        │ ExpiryWorker        │    background goroutine, credential expiry sweeps
        │ SessionSweeper      │    background goroutine, expired session cleanup
        └─────────┬───────────┘
                  │ store interfaces
                  ▼
        ┌─────────────────────┐
        │   Store layer       │
        │                     │
        │ HeartbeatStore      │    UpsertHeartbeat, PruneOlderThan
        │ DeviceStore         │    IsKnown, MarkSeen
        │ AccessEventStore    │    RecordEvent, ListEvents (door decisions)
        │ AuditStore          │    RecordAuditEntry, ListAudit (admin actions)
        │ ModuleAdminStore    │    CommissionModule, RevokeModule, door register/retire
        │ AdminUserStore      │    account records
        │ SessionStore        │    active session persistence
        │ RoleStore           │    roles and permission sets
        │ CredentialStore   │    credential lifecycle state and credential links
        │ DoorGrantStore │ per-credential per-door records, module → door
        └─────────┬───────────┘
                  │ sql.DB
                  ▼
        ┌─────────────────────┐
        │   SQLite (WAL mode) │
        │   via modernc.org   │
        │   /sqlite (pure Go) │
        └─────────────────────┘
```

### Transport layer

The server exposes two concurrent transport interfaces, both delegating to the same service layer:

**HTTP (httpapi/)**: Handles device endpoints (`POST /v1/heartbeat`, `POST /v1/access_request`, `POST /v1/provision_credential`) and admin endpoints (`/admin/v1/*`). An admin web UI is served at `/admin/ui/` (described below). Device endpoints accept both JSON and protobuf (`application/x-protobuf`) request bodies. Admin API endpoints are JSON-only. The middleware chain applies logging → session resolution → HMAC signature verification and, for access requests, the nonce and timestamp replay check (device paths only) → routing.

**gRPC (grpcapi/)**: Implements `PortunusService` with `SendHeartbeat`, `RequestAccess` and `ProvisionCredential`. This is the transport current firmware uses. Runs on a separate port and co-exists with the HTTP server, with the same TLS cert. Uses interceptors for logging, HMAC verification and replay checks. Enabled by setting `PORTUNUS_GRPC_ADDR`.

**Admin web UI (httpapi/ui*.go)**: Server-rendered HTML with htmx, using the same session cookie and RBAC checks as the admin REST API, and calling the same services. Its pages:

- **Dashboard** (`/admin/ui/`): what needs attention now: module health (stale after `PORTUNUS_MODULE_STALE_AFTER_SECONDS` without contact, or failing request signatures), pending enrollments, denials in the last 24 hours with the latest listed, and a warning when door decisions are not being recorded.
- **Access log** (`/admin/ui/access-events`) and **audit log** (`/admin/ui/audit`): filtered, keyset-paged lists of door decisions and of console and system actions. Each credential, door and module page has an Activity panel from the access log; each credential, door, module, console account and role page has a History panel from the audit log.
- **Credentials, doors, modules, accounts and roles**: list pages with filters, plus the lifecycle flows: enroll a card, grant a credential doors and set each grant's schedule, disable and archive a credential; register and retire a door; commission, replace and revoke a module; create, disable, expire and reset the password of a console account; create, edit, archive and restore a role.

A locked-out console can be recovered on the host, with the server stopped, by `portunus-server admin reset-password` (see [Recover a locked-out account](setup_server.md#recover-a-locked-out-account)).

Both transports share one replay store, so a nonce cannot be replayed across them, and both sign access decisions through `internal/devicesig`.

Both transports convert protobuf/JSON requests into domain types (`types.HeartbeatRequest`, `types.AccessRequest`, `types.ProvisionCredentialRequest`), call the same service methods, and convert the response back. This means the business logic is transport-agnostic and tested without HTTP or gRPC in the loop.

### Service layer

**HeartbeatService**: Validates the module ID, checks the device registry, upserts the heartbeat record, and returns a response indicating whether the module is known. Every heartbeat updates `last_seen_at` on the module record regardless of known status (so the server can track unknown devices trying to connect).

**AccessService**: The access decision engine. Validates module ID and credential ID, checks module registration via `DeviceRegistry.IsKnown()`, then evaluates the credential against the active policy. The policy is: (1) the `AllowAll` flag (dev/testing bypass, forbidden in `prod`), otherwise (2) the credential path: hash the raw UID with `HashCardUID`, look up the credential, require a state that can open doors (`pending_permission_assignment` or `active`) resolve the module to its door (only an access control unit on a door in service qualifies), then require a non-revoked, non-expired grant for that door, and last, that the grant's schedule (if it applies) covers now in the site time zone. There is no other path: `main.go` wires the credential and grant stores and the time zone, and `AccessService.Validate()` refuses to start without them, so a mis-wired server fails loudly instead of falling back to a weaker check. Every decision is recorded in the access event audit log (best-effort: a failed audit write never blocks a decision, and is reported on `GET /admin/v1/health`).

**ProvisionService**: Handles `ProvisionCredential` from PEUs: checks the module is a commissioned PEU, hashes the raw UID with `HashCardUID`, and creates a credential in the `created` state, which waits for an account to grant it a door.

**AdminService**: Module and door lifecycle: commission a discovered module (its type and door are then fixed), edit its display name and location, replace its hardware (a discovered module takes over its door, type and name, and the old one is revoked, in one transaction), revoke it (permanent); register and retire doors (permanent, IDs never reused). Nothing is deleted. Every change is written to the admin audit log. Credentials are not managed here: they belong to credentials (`CredentialService`).

**AuthService / AdminUserService / RoleService**: Session-based admin authentication. `AuthService` handles login, logout, and session validation via a session cookie. `AdminUserService` manages accounts and their role assignments. `RoleService` manages roles and the permission sets attached to them.

**CredentialService**: Credential lifecycle management. Handles enrolling a card (its raw UID is hashed with `HashCardUID` and never stored; optional expiry and inactivity limit; credentials have no role and no name), archiving and restoring. A credential is `inactive` from the moment its hard expiry or inactivity limit passes: a scan after that is denied and moves it, and the `ExpiryWorker` moves the rest. The worker also archives credentials inactive past `PORTUNUS_CREDENTIAL_ARCHIVE_AFTER_DAYS` and credentials never given a door; a credential's first door and first scan move it forward (see [Credential lifecycle states](database.md#credential-lifecycle-states)).

**DoorGrantService**: Manages per-credential per-door authorization grants. A grant records which credential may open which physical door, who granted it (an account, or a sponsor whose grant it copied at a PEU), an optional expiry and an optional weekly schedule (`internal/portunus/schedule`). Revocation records `revoked_at` and the revoking admin's UUID. Because grants name doors, replacing the module on a door changes nobody's access.

**SettingsService / NightlyJobs**: `SettingsService` reads and changes console settings (the `settings` table), auditing each change with its old and new values. `NightlyJobs` runs overnight jobs once a night at the start time set there, in UTC; a new start time takes effect without a restart, runs never overlap, and a run stops at a 3-hour limit.

**DashboardService / AccessLogService / AuditLogService**: Read-only services behind the dashboard, the two log pages and the Activity and History panels. They never write; who may read is checked by the caller (`access_log.list`, `audit_log.list`).

**DeviceRegistry**: Thin wrapper around `DeviceStore` that defines the "known" predicate: a module is known if it is commissioned, enabled, and not revoked. Unknown modules still get their heartbeats and access attempts recorded (for observability), but access is always denied.

**HeartbeatPruner**: Background goroutine that periodically deletes heartbeat records older than the configured retention period. Runs on a configurable interval (default 6 hours). Disabled when retention is set to 0.

### Store layer

All store interfaces are defined in `store/` as Go interfaces. The production implementation (`store/sqlite/`) uses the serialized write worker for mutations and direct reads for queries.

**Write serialization:** All write operations go through a `db.Worker` — a single goroutine that processes transactions sequentially via a buffered channel. This eliminates SQLite's "database is locked" errors under concurrent access without requiring external locking. The worker executes each write inside a transaction; callers block until their transaction commits or the context expires.

**Module auto-creation:** When a heartbeat or access request arrives from an unregistered module ID, `ensureModule()` creates a row with `enabled=0` and no `commissioned_at_ms`. This satisfies foreign key constraints for heartbeat and access event records while keeping the module in an "unknown" state. Only an explicit admin action (or dev seeding) promotes a module to commissioned.

---

## Communication protocol

### Protobuf contract

A single `.proto` file (`proto/portunus/v1/portunus.proto`) is the source of truth for the wire format between the server and access modules. Both sides generate code from this file:

| Side | Generator | Output |
|---|---|---|
| Server (Go) | `protoc` + `protoc-gen-go` / `protoc-gen-go-grpc` | `server/api/portunus/v1/*.pb.go` |
| ESP32 (C) | `protoc` + Nanopb generator | `access_module/components/portunus_proto/portunus/v1/*.pb.c/.h` |

Generated files are committed to the repo. Regeneration is only needed when the `.proto` file changes. A CI check (`task proto:check`) verifies generated code hasn't drifted from the committed version.

Compatibility rules: only append new fields (never reorder or reuse a field number), mark removed fields as `reserved`, keep optional semantics where the ESP32 may not have the data.

### Transports

The access module talks to the server over **gRPC (HTTP/2 + TLS)** only. It uses a custom gRPC client built on `nghttp2` + `esp-tls` that speaks the gRPC wire protocol (5-byte length-prefixed protobuf in HTTP/2 DATA frames) directly, without a full gRPC library. Request signatures travel as `x-portunus-sig` metadata over a canonical projection of the request fields; the access decision's signature comes back in the `x-portunus-sig` trailer. There is no firmware option for another transport.

The server also serves the same protobuf messages over **HTTP/1.1** (`Content-Type: application/x-protobuf`, or JSON) with an `X-Portunus-Sig` header over the raw body. Current firmware does not use this path; it remains for other clients and tools. Both listeners can run at once and delegate to the same service layer.

### Message types

| RPC | Request | Response | Purpose |
|---|---|---|---|
| `SendHeartbeat` | `HeartbeatRequest` (module_id, firmware_version, uptime_s, door_closed, rssi_dbm, ip, free_heap_bytes, sequence, reader_ok, strike_ok, dropped_events) | `HeartbeatResponse` (ok, known, module_id, server_time, challenge) | Periodic health telemetry; `server_time` also sets the module clock. `firmware_version` is the base version and the commit the image was built from (`0.1.0-0196f474`, `-dirty` for uncommitted changes) |
| `RequestAccess` | `AccessRequest` (module_id, card_uid, door_closed, requested_at, nonce) | `AccessResponse` (ok, known, granted, reason, module_id, server_time) | Credential tap → access decision, signed and bound to the nonce |
| `ProvisionCredential` | `ProvisionCredentialRequest` (module_id, sponsor_credential_uid, credential_uid, nonce, requested_at) | `ProvisionCredentialResponse` (credential_id, status, detail) | PEU capture → pending credential |
| `ListSponsorDoors` | `SponsorDoorsRequest` (module_id, sponsor_credential_uid, nonce, requested_at) | `SponsorDoorsResponse` (known, status, doors (names), doors_digest, truncated, detail), signed | A PEU door picker lists the sponsor's doors; the chosen rows go back as `door_mask` + `doors_digest` on `ProvisionCredential` |

---

## Data model

### Entities

```
┌──────────┐      ┌──────────────┐      ┌───────────────────┐
│  doors   │1────*│   modules    │1────*│ module_heartbeats │
└────┬─────┘      └──────┬───────┘      └───────────────────┘
     │1                  │1
     │*                  │*
┌────┴────────────────┐ ┌┴───────────────┐
│ door_grants │ │ access_events  │
│ credential × door grant │ │ every decision │
└────┬────────────────┘ │ (cred hash,    │
     │*                 │  reason, time) │
     │1                 └────────────────┘
┌────┴──────────┐
│ credentials │
│ (credentials +    │
│  credential   │
│  hash)        │
└───────────────┘

Admin console side:  admin_users ─ roles ─ role_permissions,  sessions,  audit_log
```

Records in these tables are kept rather than deleted; heartbeats, console sessions and saved role permission sets are the exceptions. See [Records are kept](database.md#records-are-kept).

**doors**: Physical door locations, the thing credentials are granted. A door can have zero or more modules installed. Doors are retired, never deleted, and their IDs are never reused.

**modules**: Access module devices, with a `module_type` (`access_control_unit`, an ACU, or `provisioning_enrollment_unit`, a PEU: provisioning/enrollment unit). An ACU opens exactly one door; a PEU has no door and carries a human-readable `location`. A module's lifecycle is: auto-created on first contact (discovered, `enabled=0`) → commissioned once (via the admin API or UI, `enabled=1`, `commissioned_at_ms` set, type and door fixed) → optionally revoked (`revoked_at_ms` set, permanent). A module is "known" only when commissioned, enabled, and not revoked. Rows are never deleted, so a module ID is never reused; SQLite triggers enforce this as well.

**module_heartbeats**: Telemetry log. Each row records one heartbeat with the module's reported health data (including door state, reader and strike health, dropped events). Subject to retention-based pruning.

**credentials**: Credentials (people) and their credential. The credential is stored only as a keyed HMAC-SHA256 hash (32 bytes) of the raw UID bytes; the raw UID is never persisted. A credential has a lifecycle state (`created`, `pending_permission_assignment`, `active`, `inactive` or `archived`; archiving is the only hold), optional expiry and inactivity limit, and no role.

**door_grants**: Which credential may open which door, who granted it, optional expiry and weekly schedule, and revocation.

**access_events**: Every access decision, granted or denied, with the module ID, credential hash, decision reason, and timestamps. Writes are best-effort (a failed write never blocks a decision) and the table is not tamper-evident; see the [gap analysis](iec62443_gap_analysis.md) roadmap item R1.3.

The admin console tables (accounts, roles, permissions, sessions and the admin `audit_log`) are covered in [Database](database.md).

### SQLite configuration

The database uses WAL (Write-Ahead Logging) journal mode for concurrent read/write access, `synchronous=NORMAL` for a performance/safety balance, and a 5-second busy timeout. Foreign keys are enforced. Indexes cover the primary query patterns: module lookups by last_seen, heartbeat queries by module+time, access event queries by module+time and credential+time, and retention-based pruning by timestamp.

Schema migrations are embedded in the server binary and applied automatically on startup inside transactions. Each migration is tracked in a `schema_migrations` table. Migrations are forward-only (there are no down migrations), and some drop or rebuild tables (for example 0016, 0018 and 0023). At startup the server checks the schema: it applies migrations it knows that are pending, and refuses to start if the database has migrations it does not know (a downgrade or the wrong file), or if an applied migration's recorded SHA-256 differs from the binary's copy (a shipped migration was edited). Every check that can stop startup (configuration, secrets, the TLS certificate, binding both listeners) runs before the database is opened, and the background workers start only once both listeners serve. Back up the database before upgrading.

---

## Security model

[Security](security.md) is the full reference; this is the summary.

### Transport encryption (TLS)

All communication between access modules and the server is encrypted using TLS (gRPC over HTTP/2). The ESP32 firmware uses ESP-IDF's mbedTLS stack with one of three certificate validation modes:

| Mode | Kconfig | Use case |
|---|---|---|
| Custom CA pinning | `PORTUNUS_TLS_USE_CUSTOM_CA=y` | LAN deployments with a private CA (recommended; required by the prod profile) |
| Mozilla CA bundle | `PORTUNUS_TLS_USE_CUSTOM_CA=n` | Servers with publicly-trusted certs (Let's Encrypt, etc.) |
| Skip verification | `PORTUNUS_TLS_SKIP_VERIFY=y` | Development only (dev profile); disables all cert validation |

For LAN deployments, `scripts/generate_certs.sh` creates a private CA and server certificate. The CA certificate is embedded in the firmware binary for certificate pinning. The server certificate carries the server's IP address (and any `--dns`/`--san` names) as Subject Alternative Names.

### Message authentication (HMAC-SHA256) and replay protection

TLS protects the transport; HMAC authenticates each message with a pre-shared key. On gRPC, the module signs a canonical projection of the request fields (for example `access|{module_id}|{card_uid}|{nonce_hex}|{requested_at}|{door_closed}`; every field the request carries is included) and sends it as `x-portunus-sig` metadata; on HTTP the signature covers the raw body bytes. The server compares in constant time and rejects a missing or invalid signature with HTTP 401 or gRPC `UNAUTHENTICATED`.

Access requests carry a 16-byte nonce and a timestamp; the server rejects a reused nonce or a timestamp more than 60 seconds off. The server signs each decision over `access_resp|{module_id}|{card_uid}|{nonce_hex}|{1 or 0}`, and the module treats a missing or wrong signature as a deny, so a captured grant cannot be replayed. Golden vectors in `proto/testdata/hmac_vectors.txt` pin every projection on both sides.

### Credential ID protection

Raw RFID credential UIDs are never stored on the server. Every path (admin UI, admin REST, PEU capture, access decision) turns the UID into bytes and hashes it with `HashCardUID`: keyed HMAC-SHA256 with `PORTUNUS_CREDENTIAL_HASH_SECRET`. The PEU sends the raw UID bytes over TLS and the server hashes them exactly as the door lookup does. The keyed HMAC prevents offline dictionary attacks against a stolen database.

### Admin API authentication

Admin endpoints (`/admin/v1/*`) are protected by session-based authentication. Administrators log in via `POST /admin/v1/login` (username + password) and receive a `portunus_session` cookie. All subsequent admin requests must include that cookie, and each endpoint checks an RBAC permission. Sessions are invalidated by explicit logout or server-enforced expiry. Admin requests bypass HMAC verification (they originate from browsers or curl, not from ESP32 firmware).

### Firmware secrets

The HMAC pre-shared key, WiFi credentials and server address are stored in the `portunus` NVS namespace (the module ID is derived from the firmware variant and the chip's factory MAC, `ac-…` or `pm-…`, so it cannot be mistyped and changes only with the hardware or the variant), separate from the firmware image, and written with `task firmware:nvs:gen` and `task firmware:nvs:flash`. NVS is not encrypted yet, so physical access to a module exposes them; encrypted NVS, secure boot and flash encryption are on the roadmap.

---

## Key design decisions

| Decision | Rationale |
|---|---|
| ESP-IDF over Arduino | Full access to FreeRTOS SMP, hardware security APIs (flash encryption, secure boot), and the component build system. |
| Module abstraction (interfaces) | Enables hardware substitution (MFRC522 → PN532, strike → mag lock) without changing FSM logic. Enables unit testing with mock implementations. |
| FreeRTOS event bus | Natural fit for ESP-IDF's SMP FreeRTOS on the dual-core ESP32-S3. Decouples components without shared mutable state. |
| Single dispatcher queue (MVP) | Simpler than per-subscriber queues. Sufficient for the current subscriber count. Documented as a scaling decision to revisit. |
| `nullptr` for absent hardware | The FSM adapts to missing hardware via capability flags rather than conditional compilation. Supports bench testing and incremental hardware integration. |
| Go for server | Strong concurrency model, single-binary deployment, excellent cross-compilation (arm64 for Pi from x86_64 dev machine with no extra toolchains). |
| Pure-Go SQLite (modernc.org) | No CGo dependency means trivial cross-compilation and no C toolchain required on the deployment target. |
| Serialized write worker | Eliminates SQLite's "database is locked" without requiring WAL-only or connection pooling complexity. Single goroutine processes all writes sequentially. |
| Protobuf as wire format | Strongly-typed contract, compact binary encoding (important for ESP32 memory), code generation for both Go and C (Nanopb). |
| Dual transport (HTTP + gRPC) | HTTP/1.1 is simpler to debug and works with curl. gRPC provides bidirectional streaming for future features. Both share the same protobuf messages. |
| HMAC over a canonical projection (gRPC) | Application-level authentication independent of TLS, computed over named fields so Nanopb and Go protobuf encoding differences cannot break it. Verifies that the message came from a holder of the shared secret, not just any TLS client. |
| Keyed HMAC-SHA256 credential hashing | Protects credential UIDs at rest with a server-side secret. Unlike bare SHA-256, keyed hashing prevents offline rainbow-table attacks on a stolen database. Secret set via `PORTUNUS_CREDENTIAL_HASH_SECRET`; required in prod. |
| One hashing scheme, done on the server | The PEU sends the raw UID bytes over TLS and the server hashes them with `HashCardUID`, the same function the door lookup uses. An earlier on-device SHA-256 step was removed (P0-1) because it made enrolled cards fail to match at the door. |
| Two firmware variants, shared layers | ACCESS_POINT and PROVISIONING_CONSOLE select different FSMs at compile time via Kconfig but share all drivers, interfaces, and services. Adding a new variant only requires a new core FSM — no changes to hardware or transport layers. |
| Credential + door authorization model | Access decisions check the credential's state (only `pending_permission_assignment` and `active` credentials open doors), its enabled flag, and a per-door authorization record. Grants name the physical door, not the module on it, so hardware can be replaced (revoke the old module, commission the new one) without touching anyone's access, and a module can never be moved to carry its grants to another door. |
| Session-based admin authentication | Admin API and UI use a session cookie obtained via `POST /admin/v1/login`. The single-key Bearer token model did not support per-user identity, audit attribution (who archived this credential), or role-based permission enforcement. |
| Forward-only migrations | No down migrations; schema changes apply at startup. Some migrations drop or rebuild tables, so take a database backup before upgrading the server. |
| Server-side access decisions | The ESP32 never decides access locally — it always asks the server. This centralizes policy, simplifies the firmware, and ensures the audit trail is complete. Offline behavior is a planned future enhancement. |
| WiFi as service, not module | WiFi is platform-intrinsic on ESP32. A service is sufficient unless alternative transports (Ethernet, cellular) are introduced, at which point it could be promoted to a full module. |
| Kconfig for build-time configuration, NVS for device configuration | Dev/prod differences are managed through sdkconfig overlays, and build-time parameters are tunable via `menuconfig`. Per-device values (WiFi, server address, HMAC secret) live in NVS so one image serves many modules and secrets stay out of the binary. The module ID is neither: it is read from the chip, so every commissioned module is one specific piece of hardware. |