# Portunus: Security

Current security model, implemented controls, and known limitations for the Portunus snapshot in this repository.

**Last updated:** December 2, 2026

For a gap analysis against IEC 62443 SL2 and the hardening roadmap, see [IEC 62443 gap analysis](iec62443_gap_analysis.md).

---

## Overview

Portunus is a LAN-first access-control system built around two main pieces:

- an **ESP32 access module** that reads an RFID credential, monitors door hardware, and sends requests to the server
- a **Go server** that decides whether access should be granted and records operational state in SQLite

In the current codebase, Portunus uses a layered security model:

1. **TLS** protects traffic in transit when enabled.
2. **HMAC-SHA256 request signing** authenticates device-originated requests when configured.
3. **Module registry checks** ensure only commissioned, enabled, non-revoked modules are treated as known.
4. **Credential and credential policy checks** ensure only authorized credentials are granted access. The production path checks credential status, enrollment state, and authorization on the module's door against `credentials` and `door_grants`, with default-deny and fail-closed behavior. Access is granted to doors, not modules, so replacing a module never moves anyone's access.
5. **Session-based admin auth** protects the admin API through cookie-backed server-side sessions.

A key detail in the current implementation: several controls are **configuration-dependent**. In the `local` profile the server can run without TLS, without HMAC enforcement, and (with `PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH=true`) without a credential hash secret. The `prod` profile refuses to start unless TLS, `PORTUNUS_HMAC_SECRET` and `PORTUNUS_CREDENTIAL_HASH_SECRET` are all set and `PORTUNUS_ALLOW_ALL` is off (`config.Validate()`).

---

## What is implemented today

| Control | Current state | Where it exists |
|---|---|---|
| TLS for HTTP server | Implemented; required by `prod` | Go HTTP server via `ListenAndServeTLS()` |
| TLS for gRPC server | Implemented; required by `prod` | Go gRPC server via `credentials.NewTLS(...)` |
| TLS for firmware gRPC client | Implemented and required | `grpc_client` uses `esp-tls` + ALPN `h2` |
| Custom CA pinning in firmware | Implemented | `access_module/certs/ca_cert.pem` embedded into firmware |
| Mozilla CA bundle fallback | Implemented | Firmware TLS configuration |
| Skip-verify dev mode | Implemented | `CONFIG_PORTUNUS_TLS_SKIP_VERIFY` |
| HMAC-SHA256 on device requests | Implemented; required by `prod` | HTTP middleware and gRPC interceptor |
| Signed access decisions, bound to the request nonce | Implemented | `server/internal/devicesig`; verified in firmware `access_protocol.cpp` |
| Nonce + timestamp replay rejection (60 s window) | Implemented when HMAC is on | `server/internal/replay`, shared by both transports |
| Secure-build assertion for firmware images | Implemented | `scripts/assert_secure_build.sh`, run by `task firmware:build:prod BOARD=<board>` and CI |
| Admin session-cookie auth | Implemented | Login/logout/change-password endpoints; `portunus_session` cookie |
| Module commissioning / enabled / revoked checks | Implemented | SQLite-backed `DeviceStore.IsKnown()` |
| Keyed HMAC-SHA256 hashing of credential IDs | Implemented | Credential registration, access checks, audit events |
| Credential + door grant access path | Implemented | Production access decision path: per door, with an optional weekly schedule per grant |
| Permanent module and door identity | Implemented | Commissioned modules keep their door and type, revoke and retire are permanent, IDs are never reused; enforced in the service and by SQLite triggers (`0030`) |
| Records are kept | Implemented; two delete paths remain | Credentials and roles are archived, grants revoked, accounts disabled; heartbeats are pruned by design, and console sessions and replaced role permission rows are still deleted. See [Records are kept](database.md#records-are-kept) |
| Request body size limits | Implemented | HTTP API handlers |
| Read-header timeout | Implemented | HTTP server |
| Serialized SQLite writes | Implemented | DB worker |

---

## Threat model

### Intended environment

Portunus is designed for private, local-network deployments such as makerspaces, workshops, small offices, and similar shared physical spaces. The server is expected to live on the same LAN as the access modules, typically on a Raspberry Pi or similar small host.

### Attacker assumptions

The current codebase is aimed at resisting:

- passive network eavesdropping
- casual LAN misuse
- unauthorized module impersonation without the shared secret
- unauthorized admin API access (bcrypt passwords, server-side sessions, RBAC)
- replay of captured access requests or access decisions
- casual database inspection of stored card data

It is **not** designed to fully resist:

- a determined attacker with physical access to the ESP32 hardware
- a compromised server host
- RFID cloning attacks against UID-only cards
- radio-layer denial of service such as Wi-Fi jamming
- replay of a captured access request within 60 seconds of a server restart (the replay store is in memory)

---

## Transport security

## HTTP server

The Go HTTP server can run in one of two modes:

- **plain HTTP** when `PORTUNUS_TLS_CERT_FILE` and `PORTUNUS_TLS_KEY_FILE` are not set
- **HTTPS** when both files are set

In other words, TLS is supported but not forced by the server binary itself. The repo currently supports secure and insecure startup depending on deployment configuration.

## gRPC server

The server can also expose an optional gRPC listener when `PORTUNUS_GRPC_ADDR` is set.

- If TLS cert/key files are configured, the gRPC server uses TLS with `MinVersion: TLS 1.2` and advertises `h2`.
- If TLS files are absent, the gRPC server still starts, but without TLS, and logs that this is not recommended for production.

## Firmware TLS modes

The ESP32 firmware supports three certificate-validation modes through Kconfig:

### 1. Custom CA pinning

Recommended for LAN deployments.

- `CONFIG_PORTUNUS_USE_TLS=y`
- `CONFIG_PORTUNUS_TLS_USE_CUSTOM_CA=y`
- `CONFIG_PORTUNUS_TLS_SKIP_VERIFY=n`

In this mode, the firmware validates the server certificate against a CA certificate embedded into the firmware image. The expected CA file path is:

```text
access_module/certs/ca_cert.pem
```

The repo includes `scripts/generate_certs.sh` (`task certs:generate`), which:

- creates a private CA on the first run and copies its certificate into `access_module/certs/ca_cert.pem`
- creates a server certificate signed by that CA, verified against the CA and the server IP before it replaces anything
- refuses to replace an existing CA unless given `--new-ca` (every module pins the CA, so rotation means reflashing all of them); `--sign-only` issues a new server cert from the existing CA

### 2. Mozilla CA bundle

Supported for deployments using a publicly trusted certificate chain.

- `CONFIG_PORTUNUS_USE_TLS=y`
- `CONFIG_PORTUNUS_TLS_USE_CUSTOM_CA=n`
- `CONFIG_PORTUNUS_TLS_SKIP_VERIFY=n`

### 3. Skip verification

Development-only mode.

- `CONFIG_PORTUNUS_USE_TLS=y`
- `CONFIG_PORTUNUS_TLS_SKIP_VERIFY=y`

This still encrypts the connection, but it does **not** authenticate the server certificate and therefore does not prevent man-in-the-middle attacks.

## Firmware transport is gRPC over TLS

Current firmware is gRPC-only: `server_comm.cpp` always uses `grpc_client`, and there is no transport Kconfig. The client uses `esp-tls` with ALPN `"h2"`. The server keeps its HTTP/1.1 device endpoints for other clients.

---

## Request authentication with HMAC-SHA256

Portunus currently uses a single pre-shared secret between the firmware and server for device request authentication.

### HTTP path

For HTTP device requests, the firmware:

1. encodes the protobuf request body
2. computes `HMAC-SHA256(secret, raw_body_bytes)`
3. hex-encodes the result
4. sends it as the `X-Portunus-Sig` header

The server’s HTTP middleware:

1. reads the raw request body bytes
2. computes the expected HMAC
3. compares the supplied and expected values using `hmac.Equal()`
4. rejects invalid or missing signatures with HTTP `401`

Important detail: on the **HTTP path**, the current server verifies the signature against the **raw request body bytes**, not against a re-marshaled message.

### gRPC path

For gRPC device requests, the firmware attaches the signature as lowercase metadata:

```text
x-portunus-sig
```

The server’s gRPC interceptor:

1. reads `x-portunus-sig` from incoming metadata
2. builds the same canonical projection string from the parsed request fields
3. computes the expected `HMAC-SHA256(secret, projection)`
4. rejects invalid or missing signatures with gRPC `UNAUTHENTICATED`

The projection is `"{type}|{module_id}|..."` and covers every field the request carries, so nothing a module reports can be changed under a valid signature. An optional bool is `1`, `0` or `-` when absent; an optional number is `-` when absent. A string field containing `|` is refused.

| RPC | Projection |
|---|---|
| `SendHeartbeat` | `heartbeat\|{module_id}\|{sequence}\|{uptime_s}\|{firmware_version}\|{ip}\|{door_closed}\|{rssi_dbm}\|{free_heap_bytes}\|{reader_ok}\|{strike_ok}\|{dropped_events}\|{hex(challenge)}` |
| `RequestAccess` | `access\|{module_id}\|{card_uid}\|{nonce_hex}\|{requested_at}\|{door_closed}` |
| `ProvisionCredential` | `provision\|{module_id}\|{hex(sponsor_credential_uid)}\|{hex(credential_uid)}\|{nonce_hex}\|{requested_at}`, then `\|{door_mask}\|{hex(doors_digest)}` with a door pick |
| `ListSponsorDoors` | `sponsor_doors\|{module_id}\|{hex(sponsor_credential_uid)}\|{nonce_hex}\|{requested_at}`; its reply is signed over `sponsor_doors_resp\|...` (see [API](api.md#post-v1sponsor_doors)) |

This differs from the HTTP path, which signs the raw body bytes. The projection approach is used on the gRPC path to avoid spurious HMAC mismatches caused by wire-format differences between Nanopb (on the ESP32) and the Go protobuf library (on the server). Both use the same pre-shared secret.

### Access response authentication

The server also signs every access decision, and the firmware verifies the signature before it unlocks or denies. The signature travels in the `x-portunus-sig` trailer on gRPC and the `X-Portunus-Sig` response header on HTTP, computed with the same pre-shared secret over:

```text
access_resp|{module_id}|{card_uid}|{nonce_hex}|{1 or 0}
```

`nonce_hex` is the request's 16-byte nonce, so a signed grant verifies only for the request that asked for it: a captured response cannot be replayed to open the door for a later read of the same card. The `access_resp` prefix keeps a response signature from ever matching a request projection. Both transports compute it in `server/internal/devicesig`; the firmware builds it in `access_module/services/server_comm/src/access_protocol.cpp`. Every projection in this section, request and response, is checked on both sides against the shared golden vectors in `proto/testdata/hmac_vectors.txt`. A response with a missing or wrong signature is treated as a deny.

### Enforcement is configuration-dependent

HMAC is only enforced when the server is started with:

```text
PORTUNUS_HMAC_SECRET
```

If that variable is empty, device requests are accepted without HMAC validation, and the nonce and timestamp replay checks are skipped too. That is useful for early development only; the `prod` profile refuses to start without it.

### Current key model

The current implementation uses **one shared HMAC secret across all modules**. That means a leaked secret affects every device that uses it. Per-device secrets are not yet implemented in this snapshot.

---

## Module authorization

A valid HMAC alone does not make a module trusted.

The server also checks whether the module is known. In the SQLite-backed `DeviceStore`, a module is considered known only if it is:

- present in the `modules` table
- `enabled = 1`
- has a non-null `commissioned_at_ms`
- has a null `revoked_at_ms`

This is the current server-side definition of an enrolled module.

Unknown modules are denied access, but the server still updates its last-seen timestamp entry for operational visibility.

---

## Who can grant door access

Portunus stores no data about people (see [Credential model plan](credential_model_plan.md)). Console accounts are people, with a username and password; they hold no card and open no door. Credentials are cards; an external system maps a credential ID to a person.

- **Accounts** with `door_grant.grant` (held by `admin` and `operator`) may grant any door in service to any credential, with any expiry and schedule. `door_grant.revoke` revokes. Because an account holds no card, there is no "doors I hold" scope.
- **Sponsors** at a PEU hand a new card a copy of their own active, unexpired grants, with the same schedule and an expiry no later than their own grant or credential, and nothing more (see [PEU sponsor flow](#peu-sponsor-flow)). Widening access is always an account's decision.
- **A sponsored credential is managed on its own** once enrolled: later changes to the sponsor's grants do not follow it.

### Last-admin protection

At least one active `admin` account with no expiry must remain. Archiving or demoting an admin, or giving one an expiry, is refused unless another admin that is not archived and has no expiry exists: an admin with a later date does not count, so two admins cannot give each other expiries and both lapse. The check runs inside the same write as the change, so two changes at once cannot both pass it.

---

## Credential handling and privacy

Portunus does **not** persist raw RFID credential IDs in the database.

### Hashing model

Credential IDs are hashed with **keyed HMAC-SHA256** using the server secret configured in `PORTUNUS_CREDENTIAL_HASH_SECRET`:

```
credential_hash = HMAC-SHA256(PORTUNUS_CREDENTIAL_HASH_SECRET, raw_uid_bytes)
```

The input is always the **raw UID bytes**, never the colon-formatted string. Every path (admin UI, admin REST, device provisioning, access decision) goes through `service.HashCardUID`, and the `"04:A3:2B:1C"` form a device sends is converted with `service.ParseCardUID` first.

This is an improvement over bare SHA-256: without the server secret, a stolen database cannot be attacked offline with pre-computed tables or brute force against known UID spaces.

`PORTUNUS_CREDENTIAL_HASH_SECRET` is required in `prod` mode. Generate a suitable key with:

```bash
openssl rand -hex 32
```

### Dev fallback: bare SHA-256

When `PORTUNUS_CREDENTIAL_HASH_SECRET` is **not set**, the server refuses to start unless `PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH=true`. With that escape hatch set, `HashCardUID` falls back to bare SHA-256:

```
credential_hash = SHA-256(card_uid)
```

The server logs a startup `WARNING` that credential IDs are being hashed without a key.

**Critical incompatibility:** bare SHA-256 hashes and keyed HMAC-SHA256 hashes of the same credential ID produce different 32-byte values. A database populated without the secret cannot be used with a server that subsequently has the secret set: every stored hash will fail to match. Re-registering all credentials is required if the secret is added to an existing database.

This fallback exists only for local development and integration testing. It must never be used in a deployment where credential data is expected to persist or migrate.

### Admin credential enrollment

**Enrolling a card** (`POST /admin/v1/credentials`): the caller supplies the card's raw UID as `card_uid` in colon-separated hex (e.g. `"04:A3:2B:1C"`), and the credential is created with its hash in one write; a credential never exists without its card. The console's Enroll Card form takes the same input. Both paths parse it to raw bytes and hash it server-side with `HMAC-SHA256(secret, rawUID)` through one shared helper, so an admin-enrolled card matches the door lookup byte for byte. Callers never supply a hash: the credential-hash secret stays on the server.

### PEU sponsor flow

The PEU enrolls a card only when an existing credential vouches for it:

1. A sponsor scans their card, the new card is scanned, and the sponsor scans again to confirm. The arm button, or any other card at the confirm step, cancels.
2. The firmware sends both **raw UIDs** in one `ProvisionCredentialRequest` over gRPC, with a 16-byte nonce and `requested_at` (TLS, HMAC-signed with projection `provision|{module_id}|{hex(sponsor_credential_uid)}|{hex(credential_uid)}|{nonce_hex}|{requested_at}`). The server checks the nonce and timestamp against the same replay store as access requests, so a captured request cannot enroll a card again or bring back a credential that has lapsed again.
3. The server computes `HashCardUID(rawUID, secret)` for both cards, the same function the door lookup uses. The sponsor must be an enabled `active` credential.
4. An unknown card becomes a credential with a copy of each of the sponsor's active, unexpired grants on doors in service, with the same schedule and an expiry no later than the sponsor's grant or credential: a sponsor never hands out more than it holds, or for longer. With no door to copy it starts `created` and opens nothing until an account grants it one. An inactive credential is refused: only an account brings it back.
5. Every outcome, refusals included, is audited with the sponsor as the actor (`actor_type = 'credential'`).

The raw UIDs cross the network only inside TLS and are never stored. `TestProvision_SponsorEnrolledCard_IsGrantedAtTheDoor` covers this path end to end, from the PEU's raw bytes to the door lookup's colon-formatted UID.

### Access decision flow

When an access request arrives:

1. the server extracts the `card_uid` from the request
2. parses the colon-separated UID and computes `HMAC-SHA256(secret, rawUID)`
3. looks up the hash in `credentials`; verifies the credential is in a state that can open doors (`pending_permission_assignment` or `active`, see [Credential lifecycle states](database.md#credential-lifecycle-states)) and enabled
4. resolves the requesting module to its door (only an access control unit on a door in service qualifies) and checks that the credential holds a non-expired, non-revoked grant for that door in `door_grants`
5. checks the grant's schedule, if it applies, in the site time zone (`PORTUNUS_TIMEZONE`). This step runs last, so a card refused for another reason learns nothing about the schedule

Access is default-deny at every step: a missing credential, a credential that is `created`, `inactive`, `archived`, disabled or in any state the code does not know, a missing, revoked or expired door grant, or a scan outside the grant's schedule all produce a denied result. A pending credential's first grant makes it `active`; that write follows the decision and cannot change it. If either store (`CredentialStore` or `DoorGrantStore`) or the site time zone is not wired at startup, `Validate()` returns a fatal error and the service never falls through to a less strict path.

### Audit trail

The access-event write path stores the HMAC-SHA256 hash in `access_events.credential_hash` when a credential ID is present. Raw IDs are never written to audit records.

Administrative changes are recorded in `audit_log` by the service layer, so the admin UI and the REST API produce identical entries. Each entry carries the acting admin (or `system`), the client address, the result (`success` or `failure`) and, for a refused action, a machine-readable reason. Recorded actions:

| Area | Actions |
|------|---------|
| Credentials | `credential.create` (enrolling a card; a refused duplicate is recorded without a credential ID), `credential.policy_update`, `credential.archive` (with how many door grants it revoked, each also recorded as `door_grant.revoked` against its door), `credential.expire` (system, one entry per credential made inactive: hard deadline or inactivity), `credential.archive` by the system (inactive past `PORTUNUS_CREDENTIAL_ARCHIVE_AFTER_DAYS`), `credential.state` (a state change with no action of its own: a first door, the last door revoked, the first scan, with `from`, `to` and `why`), `credential.activate` (an account made a pending credential active; a refusal names `credential_not_pending` or `credential_no_active_door`), `credential.reactivate` (with the inactive reason and the new expiry decision), `credential.restore` (with the doors given back and those skipped, each door given back also recorded as `door_grant.granted` with `via: restore`), `credential.sponsor_enroll` (actor: the sponsoring credential; with the PEU, the outcome, the doors copied from the sponsor, each also recorded as `door_grant.granted` against its door with `via: sponsor`, and for a refusal why: `sponsor_required`, `same_card`, `sponsor_unknown`, `sponsor_not_active`, `credential_inactive` or a duplicate; `credential.sponsor_reactivate` appears only in older entries), `credential.capture` (written before the sponsor flow), `archive_stale_pending` (system: credentials never given a door) |
| Modules and doors | `module.commission`, `module.update_details` (with the previous name and location), `module.revoke`, `module.replace` (hardware swap, naming both modules; recorded with the new module's `module.commission` and the old one's `module.revoke`), `door.register`, `door.retire` |
| Door access | `door_grant.granted` (with the schedule), `door_grant.revoked`, `door_grant.schedule_set` (with the old and new schedule) |
| Roles | `role.create`, `role.update` (with the previous name and description), `role.permissions_set` (with the permissions added and removed), `role.archive` and `role.restore` (with the role's name; a refusal because accounts hold the role records how many). Roles are archived, never deleted. Refusals record `role_exists`, `role_in_use`, `role_archived`, `role_not_archived`, `name_required`, `invalid_name`, `system_role`, `role_not_found`, `admin_role_immutable` or `permission_not_held` |
| Accounts | `admin_user.created`, `admin_user.role_assigned`, `admin_user.archived` and `admin_user.restored` (a refusal names why: `self`, `last_admin`, `already_archived`, `not_archived` or `outranks_caller`; `admin_user.enabled` and `admin_user.disabled` appear only in older entries), `admin_user.expiry_set`, `admin_user.password_change` (revokes all sessions), `admin_user.password_reset` (needs `admin_user.reset_password`; by another admin, or the host command as a `cli` actor with the OS user and host; ends the account's sessions; never records the password), `admin_user.login` (in the same write as the session), `admin_user.login_failed` (with why: `unknown_user` with no account named, `wrong_password`, `archived`, `expired`, `no_role` or `locked_out`), `admin_user.logout` |
| Requests and system | `request.forbidden` (a change request the route guard refused, against the route, with the permission it needed; reads are not recorded), `system.start` (the configuration the server started with; secrets only as whether they are set), `settings.update` (a console setting, with the old and new values; refusals too), `log.restore` (a host restore from an archive file, actor `cli` with the OS user and host, the file, the date range and the rows restored), `log.archive` (system: one per nightly archive run, with the rows moved per log, their time range, the archive years written, a hash over the batch hashes, the duration and whether it stopped at its time limit; a failed run is a `failure` with why) |

An administrative change and its audit entry are one database write (audit Q14): if the entry cannot be written, after retries while the database is busy, the change is not made and the caller sees an error. Refusals and sign-in attempts change nothing, so their entries are written on their own. A new entry's `details` must be a JSON object (migration 0006). Door decisions are different: `access_events` writes stay best-effort so a decision is never blocked. Credential hashes are never written to `audit_log`, and Portunus holds no personal data that could be: credentials have no names or labels.

### Device signature failures

A device request whose HMAC signature is missing or does not verify (on either transport) is rejected and recorded against the `module_id` the request claims: a `WARN device auth failure module=… peer=… transport=… reason=…` log line, a per-module counter on `GET /admin/v1/health` (`device_auth_failures`), and a warning banner on that module's admin UI page. The usual cause is a module whose NVS `hmac_secret` no longer matches `PORTUNUS_HMAC_SECRET`; compare SHA-256 fingerprints and re-flash NVS. The claimed id is unauthenticated, so any id that is not chip-derived counts under one `unknown` entry, at most 256 ids are tracked (least recent evicted), the log line is written for an id's 1st, 2nd, 4th, 8th... failure, and neither secret nor signature is ever logged.

### Remaining limitation

Keyed HMAC prevents offline dictionary attacks against a stolen database, but RFID UID cloning at the physical layer is still a risk. The server cannot distinguish a cloned credential from the original. For the current Portunus threat model, physical card cloning remains the more practical attack surface.

---

## Admin API security

The admin API uses **session-cookie-based authentication**, separate from the device request HMAC model.

### Session auth flow

1. A client `POST`s to `/admin/v1/login` with `{"username": "...", "password": "..."}`.
2. The server validates the password against the bcrypt hash in `admin_users`.
3. On success, the server creates a session row in the `sessions` SQLite table and sets a `portunus_session` cookie:
   - `HttpOnly`: not accessible from JavaScript
   - `Secure`: only sent over HTTPS
   - `SameSite=Strict`: not sent in cross-site requests
   The `sessions` table holds the SHA-256 of the token, never the token, so the database, its WAL or a backup yields no live session.
4. Subsequent requests to any `/admin/v1/*` or `/admin/ui/*` route are authenticated by hashing the token from the cookie and looking it up in the `sessions` table.
5. `POST /admin/v1/logout` deletes the session row and clears the cookie.
6. `POST /admin/v1/change-password` is a session-authenticated endpoint that verifies the current password before updating the bcrypt hash.

`SameSite=Strict` treats another service on the same host or IP, at a different port, as the same site. So every request also passes Go's `http.CrossOriginProtection`, which refuses a cross-origin browser write (by `Sec-Fetch-Site`, or `Origin` against `Host`), and an admin REST request with a body must be `Content-Type: application/json` (415 otherwise), since a `text/plain` form post is one a browser sends without asking.

### Forced password reset

The `admin_users.must_change_pw` flag is set to `1` on new accounts. An account in this state can authenticate, but any request other than `POST /admin/v1/change-password` is rejected until the password is changed. This enforces a password reset on the bootstrap admin account before the UI can be used.

### Accounts and RBAC

Accounts are linked to RBAC roles via `admin_users.role_id`. The role controls which named permissions the account holds. An archived role (permission `role.archive`, which also restores) cannot be given to an account, and a role an account holds cannot be archived, so no account ever holds an archived role. An archived account cannot log in regardless of credentials or session state.

The admin role holds every permission defined in the `permissions` package, across module, door, admin-user, role, credential, door-grant, and audit-log groups. The `permissions.All()` function is the single authoritative list. See [Who can grant door access](#who-can-grant-door-access).

### Admin web UI

The admin web UI served at `/admin/ui/` uses the same session cookie as the API. Unauthenticated requests to the UI redirect to the login page.

Every response under `/admin/ui` carries a strict Content-Security-Policy:

```
default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'
```

Scripts and styles load only from the server's own `/admin/ui/static/` files, and no inline script, event handler (`onclick=`) or `style=` attribute runs. A script injected into a page through an escaping bug is therefore refused by the browser, forms can only post back to the server, and `frame-ancestors 'none'` stops another site from framing the console (clickjacking). Page behavior lives in `static/ui.js`, driven by `data-confirm` and `data-copy` attributes, and htmx runs with `allowEval`, `allowScriptTags` and `includeIndicatorStyles` off. `TestTemplatesHaveNoInlineCode` fails if a template adds inline code.

### What is not used for admin routes

Admin routes do **not** use HMAC request signing (`X-Portunus-Sig`). HMAC is a device-to-server authentication mechanism only.

---

## Defensive measures in the current server

The current server includes several security-relevant hardening measures in code:

| Measure | Current behavior |
|---|---|
| Device request size cap | `4096` bytes max via `http.MaxBytesReader` / limited body reads |
| Admin request size cap | `16384` bytes max |
| Header timeout | `ReadHeaderTimeout: 5s` |
| Constant-time HMAC compare | Uses `hmac.Equal()` |
| Unknown JSON field rejection | Admin JSON decoding uses `DisallowUnknownFields()` |
| Serialized writes | SQLite writes funnel through a single worker to reduce lock contention |
| Graceful shutdown | HTTP shutdown + gRPC graceful stop on SIGINT/SIGTERM |
| Admin UI Content-Security-Policy | No inline script or style, same-origin only, no framing (see [Admin web UI](#admin-web-ui)) |

These measures do not replace authentication, but they improve robustness against malformed or abusive requests.

---

## Firmware secret handling and current limitations

The firmware reads its deployment values at boot from the `portunus` NVS namespace (`components/portunus_nvs`), written with `task firmware:nvs:gen` and `task firmware:nvs:flash`:

- Wi-Fi SSID and password
- HMAC shared secret
- server host and gRPC port

They are not in Kconfig or the firmware image. NVS is **not encrypted** today, so anyone who can read the module's flash can read them. Treat `access_module/nvs_config.csv` and `build/nvs.bin` as secrets. A prod image halts if NVS is missing; only a dev image falls back to `CONFIG_PORTUNUS_DEV_*` values.

The module ID is not stored: the firmware derives it from its variant and the chip's factory base MAC (`ac-` or `pm-` plus twelve hex digits of a SHA-256 over both), and the server commissions only IDs of that form and reads the module's type from the prefix. It is an identifier, not a credential: until per-device mTLS (gap analysis R1.2) binds it to a key, anyone with the HMAC secret can claim any ID.

### Not currently implemented as an active repo workflow

The following security features are **not** part of the current implemented Portunus workflow in this snapshot:

- ESP32 flash encryption
- ESP32 secure boot
- encrypted NVS-backed secret storage
- OTA signing / OTA verification flow
- per-device HMAC secrets or mutual TLS (device client certificates)
- disabling JTAG, the serial console or ROM download mode in prod images
- tamper detection or key zeroization
- an offline credential cache on the module (it denies every card while the server is unreachable)
- tamper-evident or off-host audit logging

Some of these are reasonable future hardening steps, but they should not be described as active protections in the current codebase.

---

## Replay protection

Access requests are protected against replay at the application layer whenever HMAC is enabled (always, in `prod`):

- Each `AccessRequest` carries a random 16-byte `nonce` and an RFC 3339 `requested_at`, both covered by the request signature.
- The server rejects a request whose nonce was already seen from that module, or whose `requested_at` is missing or more than 60 seconds from the server clock (`server/internal/replay`). One store instance is shared by the HTTP and gRPC transports, so a nonce cannot be replayed across them.
- The server's signed decision is bound to that nonce (see "Access response authentication"), so a captured grant cannot be replayed to the module.
- A nonce is remembered until its `requested_at` plus 60 seconds, so a module whose clock runs ahead leaves no gap between the nonce being forgotten and the request leaving the window.
- Modules set their clock from the server's heartbeat response and re-sync hourly, keeping drift well inside the window.

Heartbeats cannot carry a timestamp: the module sets its clock from the reply. With HMAC on, each heartbeat reply carries a random 16-byte `challenge` instead, which the module signs into its next heartbeat. A heartbeat without the current challenge (the first after a boot or a server restart, or a replay, whose challenge is spent) gets a fresh challenge and the time back but is not recorded, so a captured heartbeat cannot keep a module looking alive. A module therefore shows up one heartbeat interval after it boots or the server restarts.

Known limits:

- The replay store is in memory. After a server restart, a request captured in the preceding 60 seconds could be accepted once.
- The heartbeat response that sets the module clock is protected by TLS only, not by an application-layer signature.

---

## Known accepted risks in the current project

These are the most important current limitations to be clear about:

### RFID UID cloning

The current access flow is based on card UID-style identification. That is practical for the project’s current phase, but it is not strong cryptographic card authentication.

### Physical access to the ESP32

Because secure boot and flash encryption are not part of the current workflow, someone with enough physical access to the module may be able to extract firmware-stored secrets.

### Server compromise

If the server host is compromised, the attacker controls access decisions and database contents. Portunus assumes the host operating system is administered separately and sensibly.

### Console sign-in

Five failed sign-ins from one host within 60 seconds lock that host out, but the limiter checks before the password is verified and counts after, so parallel attempts can exceed it. Sign-ins, failed sign-ins and lockouts are not yet written to the audit log. Both are scheduled in the [audit remediation plan](audit/remediation_plan.md#phase-3-audit-and-accounts).

### Wi-Fi denial of service

Portunus cannot defend against radio-layer jamming or general Wi-Fi disruption.

### Physical bypass of the door hardware

Portunus controls an electronic access path. It does not replace the need for physically robust locks, strike hardware, enclosure design, and door construction.

---

## Strongest currently supported deployment posture

For the current codebase, the strongest practical setup is:

### Server

- set `PORTUNUS_TLS_CERT_FILE` and `PORTUNUS_TLS_KEY_FILE`
- set `PORTUNUS_HMAC_SECRET`
- set `PORTUNUS_CREDENTIAL_HASH_SECRET` (generate with `openssl rand -hex 32`)
- leave `PORTUNUS_ALLOW_ALL` unset or `false`
- commission modules through the admin API
- change the bootstrap admin password on first login (enforced by `must_change_pw`)
- enroll credentials and grant door access through the admin API

### Firmware

- enable TLS
- keep `TLS_SKIP_VERIFY` disabled
- use `TLS_USE_CUSTOM_CA` with a generated private CA for LAN deployment
- enable HMAC signing
- ensure the module's NVS `hmac_secret` exactly matches the server secret (compare SHA-256 fingerprints, never the values)
- treat `nvs_config.csv` and `build/nvs.bin` as secrets: they hold the HMAC secret in plain text
- build with `task firmware:build:prod BOARD=<board>`, which fails if the compiled image is not deployable

This is the best match to the project’s current intended security posture.

---

## What this document intentionally does not claim

To stay aligned with the current repository, this document does **not** claim that Portunus already has:

- a finished production overlay workflow for ESP32 hardening
- mandatory TLS or HMAC outside the `prod` profile
- hardware-backed secret protection on the firmware side
- replay protection that survives a server restart
- cryptographically strong smart-card authentication

Those may be good next steps, but they are not the current implemented baseline.

---

## Related documentation

- [Architecture](architecture.md)
- [API reference](api.md)
- [Server setup](setup_server.md)
- [Firmware setup](setup_firmware.md)
- [Access module setup and architecture](../access_module/README.md)
- [IEC 62443 gap analysis and roadmap](iec62443_gap_analysis.md)
- [Shared secrets setup](shared_secrets_setup.md)