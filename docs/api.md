# Portunus: API Reference

## Overview

The Portunus server exposes:

- **Device API** over gRPC (`PortunusService`, see [gRPC API](#grpc-api)), which is what current firmware uses, and the same three operations over HTTP/1.1 (`/v1/*`). Authenticated with HMAC-SHA256 request signing. The HTTP endpoints accept JSON or protobuf (`application/x-protobuf`).
- **Admin API** (`/admin/v1/*`): used by administrators to manage modules, doors, credentials, and authorizations. Authenticated via session cookie. JSON only.

An **Admin UI** is also available at `/admin/ui/` for browser-based management.

---

## Authentication

### Device endpoints (HMAC)

When `PORTUNUS_HMAC_SECRET` is set (always in `prod`), every `POST` to `/v1/*` must include an `X-Portunus-Sig` header containing `HMAC-SHA256(secret, request_body)` hex-encoded. The server rejects requests with missing or invalid signatures with HTTP 401.

Access requests must also carry a 16-byte `nonce` and a `requested_at` timestamp. The server rejects a reused nonce, or a timestamp missing or more than 60 seconds from its clock, with HTTP 401 (`missing_nonce` or `replay`). It signs its decision: the response carries `X-Portunus-Sig` over `access_resp|{module_id}|{card_uid}|{nonce_hex}|{1 or 0}`, and firmware treats a missing or wrong signature as a deny. See [Security: request authentication](security.md#request-authentication-with-hmac-sha256).

Set the shared secret via `PORTUNUS_HMAC_SECRET` on the server and the `hmac_secret` NVS key on each module (see [Firmware setup: Device configuration and secrets](setup_firmware.md#device-configuration-and-secrets-nvs)).

### Admin endpoints (session cookie)

All `/admin/v1/*` endpoints (except `POST /admin/v1/login`) require a valid session. Obtain a session by calling `POST /admin/v1/login` with username and password. The server responds with a `Set-Cookie: portunus_session=...` header. Include that cookie in subsequent requests.

Sessions are invalidated by `POST /admin/v1/logout` or when the server removes them on expiry. HMAC request signing is not used for admin endpoints.

---

## Device API

### POST /v1/heartbeat

Periodic health check from an access module.

**Request body:**

```json
{
  "module_id": "ac-000000000001",
  "firmware_version": "0.1.0-0196f474",
  "uptime_s": 3600,
  "free_heap_bytes": 180000,
  "sequence": 42,
  "ip": "192.168.1.50",
  "rssi_dbm": -45,
  "door_closed": true,
  "reader_ok": true,
  "strike_ok": true,
  "dropped_events": 0,
  "challenge": "3q2+7wABAgMEBQYHCAkKCw=="
}
```

`module_id` must be a chip-derived ID (`ac-` or `pm-` and 12 hex digits); anything else is refused with 400 `invalid_module_id` before anything is recorded. `door_closed`, `reader_ok` and `strike_ok` are optional (omitted when the module lacks that hardware); `dropped_events` counts events lost to a full queue since boot. `challenge` (base64) echoes the one the previous reply carried; with HMAC on, a heartbeat without the current challenge only gets a new one and the time back, and is not recorded.

**Response (200):**

```json
{
  "ok": true,
  "known": true,
  "module_id": "ac-000000000001",
  "server_time": "2026-03-23T12:00:00Z",
  "challenge": "q83vAQIDBAUGBwgJCgsMDQ=="
}
```

`challenge` is present only when HMAC is on. `known` is `true` when the module is commissioned, enabled, and not revoked.

### POST /v1/access_request

Credential tap event: the module sends the credential UID and receives a grant/deny decision.

**Request body:**

```json
{
  "module_id": "ac-000000000001",
  "card_uid": "04:A3:2B:1C",
  "door_closed": true,
  "requested_at": "2026-03-23T12:00:00Z",
  "nonce": "q83vEjRWeJCrze8SNFZ4kA=="
}
```

`nonce` is 16 random bytes (base64 in JSON, raw bytes in protobuf) and, like `requested_at`, is required when HMAC is enabled.

**Response (200, known module, access granted):**

```json
{
  "ok": true,
  "known": true,
  "granted": true,
  "reason": "credential_allowed",
  "module_id": "ac-000000000001",
  "server_time": "2026-03-23T12:00:00Z"
}
```

**Response (200, known module, access denied):**

```json
{
  "ok": true,
  "known": true,
  "granted": false,
  "reason": "credential_not_authorized",
  "module_id": "ac-000000000001",
  "server_time": "2026-03-23T12:00:00Z"
}
```

**Response (403, unknown module):**

```json
{
  "ok": false,
  "known": false,
  "granted": false,
  "reason": "unknown_module",
  "module_id": "door-999",
  "server_time": "2026-03-23T12:00:00Z"
}
```

**Access decision logic (in priority order):**

1. If the module is not commissioned/enabled → deny with `unknown_module`.
2. If `PORTUNUS_ALLOW_ALL=true` → grant with `allow_all`.
3. Credential access + door authorization path (production, when credential stores are configured):
   - Parse the colon-separated UID; if malformed → deny with `invalid_credential_format`.
   - Find the door the module opens. A PEU → deny with `module_not_access_point`; an access control unit with no door → `module_unassigned`; a retired door → `door_retired`.
   - Hash the raw UID bytes (`HashCardUID`), look up the credential in `credentials`.
   - If not found → deny with `credential_not_found`.
   - If the credential is `created` (no door yet), `inactive` or `archived` → deny with `credential_created`, `credential_inactive` or `credential_archived`. Only `pending_permission_assignment` and `active` credentials go on (see [Credential lifecycle states](database.md#credential-lifecycle-states)).
   - If the credential is past its hard expiry or inactivity limit → deny with `credential_inactive`, and move it to `inactive` at once.
   - Look up the authorization for this credential and the module's door.
   - If none found → deny with `credential_not_authorized`.
   - If authorization is revoked → deny with `authorization_revoked`.
   - If authorization is expired → deny with `authorization_expired`.
   - If the grant's schedule applies: no usable day → deny with `schedule_empty`; no window covers the scan in the site time zone (`PORTUNUS_TIMEZONE`) → deny with `outside_schedule`. The schedule is checked last, so a card refused for another reason never learns the schedule.
   - Otherwise → grant with `credential_allowed`. A `pending_permission_assignment` credential's first grant makes it `active`; that write follows the decision and never changes it.

A store failure during the lookup returns an error (HTTP 500 / gRPC `Internal`), never a grant.

### POST /v1/provision_credential

Used by the PEU (PROVISIONING_CONSOLE firmware) for the sponsor flow: an active credential, the sponsor, scans their card, the credential scans theirs, and the sponsor scans again to confirm. The module must be a commissioned PEU (`module_type` `provisioning_enrollment_unit`).

The firmware sends `module_id`, **`sponsor_credential_uid`** (field 8) and **`credential_uid`** (field 5), the raw UID bytes of both cards (1 to 10 bytes each), and the replay fields **`nonce`** (field 9, 16 random bytes) and **`requested_at`** (field 10), checked as on access requests. The server hashes both UIDs with `HashCardUID`, the same keyed HMAC-SHA256 the door lookup uses, and answers with one `status`:

| `status` | When |
|---|---|
| `ENROLLED` | The credential card is unknown: a new credential is created, recording the sponsor and the PEU, with a copy of each of the sponsor's active, unexpired grants on a door in service (same schedule; it expires no later than the sponsor's grant or the sponsor's own credential expiry, whichever is first; `granted_by_credential_id` = the sponsor). A sponsor never hands out more than it holds; only an account grants beyond that. With a door the credential starts `pending_permission_assignment`, otherwise `created`, and one never given a door is archived after `PORTUNUS_PENDING_TTL_DAYS`. Each copied grant is audited as `door_grant.granted` against its door, and the `credential.sponsor_enroll` entry lists the doors. After enrollment the credential is managed on its own: later changes to the sponsor's access do not affect it |
| `REACTIVATED` | Retired: a PEU no longer brings back a lapsed credential. Older servers sent it |
| `SPONSOR_NOT_ACTIVE` | The sponsor card is unknown, not an `active` credential, or past its own expiry or inactivity limit |
| `NOT_REACTIVATABLE` | The credential is `inactive`: only an account with `credential.reactivate` brings it back, never a sponsor at a PEU |
| `DUPLICATE_PENDING`, `DUPLICATE_ACTIVE`, `DUPLICATE_INACTIVE` | The credential card already belongs to a credential that has not scanned yet, an active one, or an archived one |
| `DOORS_CHANGED` | The request carried a door pick, but the sponsor's door list changed since the PEU showed it (a grant revoked or added, a door renamed or retired). Nothing is created; the PEU lists the doors again |
| `UNAUTHORIZED` | No sponsor was sent (firmware older than the sponsor flow), the sponsor and credential cards are the same, the module is not a PEU, or a door pick chose no listed door |

Every outcome, refusals included, is audited as `credential.sponsor_enroll` with the sponsor as the actor (`credential.sponsor_reactivate` appears only in older entries). `PENDING_CREATED` (7) is retired: the unsponsored capture path that returned it is gone.

**Door pick** (audit Q12). A PEU with a door picker first lists the sponsor's doors ([`POST /v1/sponsor_doors`](#post-v1sponsor_doors)), and the sponsor ticks the ones to hand on. The request then carries **`door_mask`** (field 11; bit `i` picks row `i` of the list) and **`doors_digest`** (field 12; the list's digest). Inside the enrollment write the server rebuilds the sponsor's list: a different digest refuses with `DOORS_CHANGED`, and otherwise exactly the picked doors are copied, each with the same schedule and expiry cap as above. The audit entry records `picked: true`. Without `doors_digest`, every door is copied, as for a PEU without a picker. When set, both fields are in the signed projection.

Fields 1, 3, 4, 6 and 7 (`operator_uuid`, `credential_hash`, `role_id`, `operator_credential_uid`, `provision_mode`) are reserved; they belonged to the retired two-scan flow.

### POST /v1/sponsor_doors

The doors a sponsor can hand on, for a PEU's door picker. The request carries `module_id`, `sponsor_credential_uid` (the sponsor's raw card UID), `nonce` and `requested_at`, checked as on provisioning. Only a commissioned PEU and an active sponsor (not lapsed) get a list:

```json
{
  "known": true,
  "status": "ok",
  "door_names": ["Annex", "Front", "Workshop"],
  "doors_digest": "ABEiM0RVZneImaq7zN3u/w==",
  "truncated": false
}
```

`status` is `ok`, `unauthorized` (not a PEU) or `sponsor_not_active`. Doors are listed by name, then door ID, at most 32 (`truncated` when the sponsor holds more), with only their names, cut to 32 bytes: the PEU picks rows by position and never sees a door ID. `doors_digest` is the first 16 bytes of a SHA-256 over the listed doors' full IDs and names, so any change to the list changes it. The reply is signed in `X-Portunus-Sig` (gRPC: the `x-portunus-sig` trailer) over `sponsor_doors_resp|{module_id}|{nonce_hex}|{status number}|{hex(digest)}|{truncated 0/1}|{name}|{name}...`, so the PEU shows only names the server sent. An unregistered module gets 403 `unknown_module`.

---

## gRPC API

Current firmware uses this API, not the HTTP device endpoints. Enable it with `PORTUNUS_GRPC_ADDR` (for example `:50051`); it uses the same TLS cert and key as HTTPS (firmware requires TLS). Service `portunus.v1.PortunusService` (`proto/portunus/v1/portunus.proto`):

| RPC | Request | Response | Same as |
|---|---|---|---|
| `SendHeartbeat` | `HeartbeatRequest` | `HeartbeatResponse` | `POST /v1/heartbeat` |
| `RequestAccess` | `AccessRequest` | `AccessResponse` | `POST /v1/access_request` |
| `ProvisionCredential` | `ProvisionCredentialRequest` | `ProvisionCredentialResponse` | `POST /v1/provision_credential` |
| `ListSponsorDoors` | `SponsorDoorsRequest` | `SponsorDoorsResponse` | `POST /v1/sponsor_doors` |

The messages carry the same fields as the HTTP bodies above; both transports call the same service layer, so decisions and reasons are identical.

- **Request signing:** when HMAC is enabled, each call carries `x-portunus-sig` metadata: hex `HMAC-SHA256(secret, projection)`, where the projection is `heartbeat|{module_id}|{sequence}|{uptime_s}|{firmware_version}|{ip}|{door_closed}|{rssi_dbm}|{free_heap_bytes}|{reader_ok}|{strike_ok}|{dropped_events}|{hex(challenge)}`, `access|{module_id}|{card_uid}|{nonce_hex}|{requested_at}|{door_closed}` `provision|{module_id}|{hex(sponsor_credential_uid)}|{hex(credential_uid)}|{nonce_hex}|{requested_at}` (then `|{door_mask}|{hex(doors_digest)}` when a door pick is sent) or `sponsor_doors|{module_id}|{hex(sponsor_credential_uid)}|{nonce_hex}|{requested_at}`. Every field is signed; an optional bool is `1`, `0` or `-`, an optional number `-` when absent. The golden vectors in `proto/testdata/hmac_vectors.txt` pin these formats on both sides. Calls are limited to 4 KiB messages and 4 concurrent streams per connection, and with HMAC on a call with no `x-portunus-sig` is refused before its message is read. The firmware sends `grpc-timeout`; the server does not decide an access request whose caller has stopped waiting.
- **Response signing:** `RequestAccess` returns the decision signature in the `x-portunus-sig` trailer, over the same `access_resp|...` projection as HTTP; `ListSponsorDoors` signs its list the same way (`sponsor_doors_resp|...`).
- **Errors:** a missing or bad signature, a missing nonce or a replayed request returns `Unauthenticated`; a malformed `module_id`, `card_uid` or `credential_uid` returns `InvalidArgument`; `ProvisionCredential` or `ListSponsorDoors` from an unregistered module returns `NotFound`; store failures return `Internal`.
- **Reflection** is enabled only outside the `prod` profile.

---

## Admin API

All admin endpoints return JSON. Errors follow this format:

```json
{
  "ok": false,
  "error": "error_code",
  "message": "Human-readable description"
}
```

All endpoints require a valid session cookie (obtained via `POST /admin/v1/login`) and sufficient role permissions. A missing or expired session returns HTTP 401. Insufficient permissions return HTTP 403.

No admin route deletes a record. Routes that "remove" something revoke, retire, archive or disable it and keep the row; see [Records are kept](database.md#records-are-kept).

### Session management

#### POST /admin/v1/login

Authenticate as an account. Returns a session cookie.

**Request:**

```json
{
  "username": "admin",
  "password": "your-password"
}
```

**Response (200):**

```json
{ "ok": true }
```

On success, the server sets `Set-Cookie: portunus_session=<token>; HttpOnly; SameSite=Strict` (with the `Secure` flag when TLS is enabled). Include this cookie in all subsequent admin requests. Every admin REST request with a body must send `Content-Type: application/json` (415 `unsupported_media_type` otherwise), and a browser write from another origin is refused with 403.

**Response (401):** Invalid username or password.

#### POST /admin/v1/logout

Invalidate the current session.

**Response (200):**

```json
{ "ok": true }
```

The `portunus_session` cookie is cleared regardless of whether the session was valid.

#### POST /admin/v1/change-password

Change the authenticated user's password. Requires a valid session; no additional permission is needed.

**Request:**

```json
{
  "current_password": "old-password",
  "new_password": "new-password"
}
```

**Response (200):**

```json
{ "ok": true }
```

**Response (401):** Current password is incorrect.

---

### Modules

A module appears the first time it reports in (heartbeat or request), under the ID its hardware gives it, with `status: "discovered"`. Firmware derives that ID from its variant and the chip's factory MAC: `ac-` (an access control unit) or `pm-` (a PEU), then the first twelve lowercase hex digits of SHA-256 over `{prefix}|{mac_hex}`, for example `ac-6d0f1c73aba8` (vectors in `proto/testdata/module_id_vectors.txt`). Only IDs of that form can be commissioned, so every commissioned module is one specific chip running one variant, and its type is read from its prefix. It is then commissioned once, with (for an access control unit) a door. **The type and door are fixed from then on**: access is granted to doors, so moving a module between doors would silently move who can open them. To replace hardware, revoke the old module and commission the new one; the door's grants are untouched. Modules are never deleted, and **a revoke is permanent**: a revoked module ID is never trusted or commissioned again.

#### GET /admin/v1/modules

List all modules, revoked ones included.

**Response (200):**

```json
{
  "ok": true,
  "modules": [
    {
      "module_id": "ac-6d0f1c73aba8",
      "door_id": "door_main",
      "display_name": "Main entrance",
      "module_type": "access_control_unit",
      "status": "active",
      "enabled": true,
      "commissioned": true,
      "commissioned_at": "2026-03-23T12:00:00Z",
      "last_seen_at": "2026-03-23T14:30:00Z",
      "last_ip": "192.168.1.50",
      "last_fw_version": "0.1.0",
      "last_wifi_rssi": -45,
      "created_at": "2026-03-23T12:00:00Z"
    }
  ]
}
```

`status` is `discovered` (seen in a heartbeat or request but never commissioned), `active` or `revoked`; revoked modules also carry `revoked_at`. A PEU has no `door_id` and carries a `location` instead.

#### GET /admin/v1/modules/{module_id}

Get details for a single module.

**Response (200):** `{"ok": true, "module": {...}}`, the module in the same shape as one entry in the list above.

**Response (404):** Module not found.

#### POST /admin/v1/modules/{module_id}/commission

Commission a discovered module. Requires `module.register`.

**Request:**

```json
{
  "module_type": "access_control_unit",
  "door_id": "door_main",
  "display_name": "Main entrance"
}
```

The type comes from the ID's prefix: `ac-` is `access_control_unit` (a door reader) and `pm-` is `provisioning_enrollment_unit` (a PEU; `ProvisionCredential` accepts only those). `module_type` is optional; when sent it must match the prefix. An access control unit needs `door_id`, a door in service. A PEU has no door and needs `location` instead (for example `"Front desk, building A"`). Unknown fields are rejected.

**Response (200):** `{"ok": true, "module": {...}}`.

**Response (400):** `bad_json`, `invalid_module_id` (not a chip-derived `ac-…` or `pm-…` ID, so older firmware with a configured ID), `invalid_module_type`, `module_type_mismatch` (the `module_type` sent disagrees with the ID's prefix), `module_door_required`, `module_door_not_allowed`, `module_location_required` or `door_not_found`. **Response (404):** module not found (it has never reported in). **Response (409):** `module_already_commissioned`, `module_revoked` or `door_retired`.

#### POST /admin/v1/modules/{module_id}/details

Change a module's human-facing `display_name` and `location`. Requires `module.edit`. The door and type cannot be changed. The audit entry records the previous values.

**Request:**

```json
{ "display_name": "Front entrance", "location": "" }
```

**Response (200):** `{"ok": true, "module": {...}}`. **Response (400):** `bad_json` or `module_location_required` (a commissioned PEU must keep a location). **Response (404):** module not found. **Response (409):** `module_revoked`.

#### POST /admin/v1/modules/{module_id}/revoke

Permanently revoke a module (sets `enabled=0`, records `revoked_at`). The module receives `known=false` on subsequent heartbeats and access requests, forever. Credential grants are on doors, so revoking a module changes nobody's access.

**Response (200):**

```json
{ "ok": true, "module_id": "ac-6d0f1c73aba8", "status": "revoked" }
```

**Response (404):** module not found. **Response (409):** `module_revoked` (already revoked).

#### POST /admin/v1/modules/{module_id}/replace

Replace a commissioned module's hardware. The new module, a discovered one with a chip-derived ID of the same type (prefix) that has never been commissioned, is commissioned with this module's door (or location, for a PEU), type and display name, and this module is revoked permanently, in one transaction: if either step fails, neither happens. Grants belong to doors, so nobody's access changes. Nothing is rebound: the old module keeps its door, revoked, as history. Requires both `module.register` and `module.revoke`.

**Request:**

```json
{ "new_module_id": "ac-a1b2c3d4e5f6" }
```

**Response (200):**

```json
{ "ok": true, "replaced_module_id": "ac-6d0f1c73aba8", "module": { "module_id": "ac-a1b2c3d4e5f6", "door_id": "front", "status": "active", "...": "..." } }
```

**Response (400):** `invalid_module_id` (the new ID is not chip-derived), `module_type_mismatch` (the new module's prefix names another type), `same_module`. **Response (404):** either module not found. **Response (409):** `module_not_commissioned` or `module_revoked` (the old module is not in service), `replacement_not_discovered` (the new module was commissioned or revoked before).

Audited as `module.replace` (naming both IDs), plus `module.commission` for the new module and `module.revoke` for the old one.

---

### Doors

Doors are where access is granted. A door is never deleted: it is **retired**, permanently, and its ID is never reused.

#### POST /admin/v1/doors

Register a door.

**Request:**

```json
{
  "door_id": "door_main",
  "name": "Main Entrance",
  "location": "Building A, Floor 1"
}
```

**Response (201):**

```json
{
  "ok": true,
  "door": {
    "door_id": "door_main",
    "name": "Main Entrance",
    "location": "Building A, Floor 1",
    "retired": false,
    "created_at": "2026-03-23T12:00:00Z"
  }
}
```

**Response (400):** `bad_json` or `validation_error`. **Response (409):** `door_id_taken` (the ID was used before, including by a retired door).

#### GET /admin/v1/doors

List all doors, retired ones included (`retired: true`, with `retired_at`).

#### GET /admin/v1/doors/{door_id}

Get one door: `{"ok": true, "door": {...}}`. **Response (404):** door not found.

#### POST /admin/v1/doors/{door_id}/retire

Permanently retire a door. Requires `door.retire`. Every active grant on the door is revoked in the same transaction and kept as history.

**Response (200):**

```json
{ "ok": true, "door_id": "door_main", "revoked_grants": 3 }
```

**Response (404):** door not found. **Response (409):** `door_has_active_modules` (revoke the door's modules first) or `door_retired`.

---

### Credentials

Credentials represent physical people enrolled in the access system. A credential has a lifecycle status, optionally a credential (RFID UID hash), and per-door authorizations; credentials have no role (roles apply only to accounts).

Credential records are created in two ways:
- **Admin-provisioned:** `POST /admin/v1/credentials` creates the credential directly.
- **Console-provisioned:** A PROVISIONING_CONSOLE firmware device submits a credential and the server creates a pending credential. An admin then reviews and grants authorizations via the pending queue.

#### GET /admin/v1/credentials

List all credentials.

**Response (200):**

```json
{
  "ok": true,
  "credentials": [
    {
      "credential_id": "550e8400-e29b-41d4-a716-446655440000",
      "state": "active",
      "state_changed_at": "2026-03-02T09:00:00Z",
      "expires_at": "2027-01-01T00:00:00Z",
      "inactivity_limit_days": 90,
      "activated_at": "2026-03-02T09:00:00Z",
      "last_access_at": "2026-04-20T08:30:00Z",
      "created_at": "2026-03-01T00:00:00Z",
      "created_by_uuid": "admin-uuid"
    }
  ]
}
```

`credential_id` is the opaque key an external system joins on; no part of the card's hash is ever returned. `state` is one of `created`, `pending_permission_assignment`, `active`, `inactive` and `archived` (see [Credential lifecycle states](database.md#credential-lifecycle-states)); an inactive credential also carries `inactive_reason` (`hard_expiry` or `inactivity`), and an archived one `archived_at` and `archived_by_uuid`. `activated_at` is the credential's first successful scan.

#### GET /admin/v1/credentials/pending

List the credentials waiting for a door (state `created`), whether captured at a PEU or created over the API. Oldest first.

**Response (200):** Same shape as `GET /admin/v1/credentials`.

#### GET /admin/v1/credentials/{credential_id}

Get a single credential record.

**Response (200):**

```json
{
  "ok": true,
  "credential": { "...same fields as list..." }
}
```

**Response (404):** Credential not found.

#### POST /admin/v1/credentials

Enroll a card. The request carries the card's raw RFID UID; the server hashes it with HMAC-SHA256, producing the same hash as the PEU enrollment path, and stores only the hash. A credential never exists without its card. It starts in the `created` state and opens no door until it is granted one ([`POST /admin/v1/doors/{door_id}/grants`](#post-adminv1doorsdoor_idgrants)).

**Request:**

```json
{
  "card_uid": "04:A3:2B:1C",
  "expires_at": "2027-01-01T00:00:00Z",
  "inactivity_limit_days": 90
}
```

`card_uid` is required. `expires_at` (RFC 3339) and `inactivity_limit_days` are optional: omit them for no hard deadline or inactivity policy. A precomputed hash is never accepted.

**Response (201):**

```json
{
  "ok": true,
  "credential": {
    "credential_id": "550e8400-e29b-41d4-a716-446655440000",
    "state": "created",
    "state_changed_at": "2026-04-22T10:00:00Z",
    "created_at": "2026-04-22T10:00:00Z"
  }
}
```

**Response (400):** `bad_json`, `invalid_credential_id` (missing or not colon-separated hex) or `invalid_expires_at`.

**Response (409):** The card is already enrolled: `duplicate_credential_pending` (it has not scanned yet), `duplicate_credential_active`, or `duplicate_credential_inactive` (inactive or archived: reactivate or restore it instead of enrolling it again).

#### POST /admin/v1/credentials/{credential_id}/archive

Archive a credential. Moves it to `archived` and records `archived_at` and `archived_by_uuid` from the session. In the same transaction it revokes the credential's active door grants (`revoked_reason = 'credential_archived'`), so no door lists an archived credential as having access; each revocation is audited as `door_grant.revoked` against its door. [Restore](#post-adminv1credentialscredential_idrestore) brings the credential back with those doors.

**Response (200):**

```json
{ "ok": true, "credential_id": "550e8400-...", "status": "archived", "revoked_grants": 2, "revoked_doors": ["front", "lab"] }
```

**Response (409):** `already_archived`. Archiving twice is refused, so a restore still gives back the doors the first archive revoked.

#### POST /admin/v1/credentials/{credential_id}/activate

Make a `pending_permission_assignment` credential `active` now, as its first successful scan would. An active credential can sponsor at a PEU, so this is how the first sponsor on a new database is made: enroll the card, grant it a door, then activate it. The credential must hold at least one active, unexpired door grant. `activated_at` keeps the first activation, and the inactivity clock starts again. Requires `credential.activate` (admin and operator). No request body.

**Response (200):** `{"ok": true, "credential": {...}}` with the credential as `GET /admin/v1/credentials/{credential_id}` returns it.

**Response (404):** `not_found`. **Response (409):** `credential_not_pending` (any other state; a `created` credential needs a door first) or `credential_no_active_door` (its grants have all expired). Audited as `credential.activate`, refusals included.

#### POST /admin/v1/credentials/{credential_id}/reactivate

Bring an `inactive` credential back to `pending_permission_assignment`, with the doors it kept while inactive. It is let in again at once; its next successful scan makes it `active`, and the inactivity clock starts again. Requires `credential.reactivate` (admin and operator).

**Request:** both fields optional.

```json
{ "expires_at": "2027-06-01T00:00:00Z", "no_expiry": false }
```

If the credential's expiry has passed (always so after a hard expiry), the request must carry a future `expires_at` or `"no_expiry": true`; otherwise the expiry is left as it is unless one of them is sent. Unknown fields are rejected.

**Response (200):** `{"ok": true, "credential": {...}}` with the credential as `GET /admin/v1/credentials/{credential_id}` returns it.

**Response (400):** `bad_json`, `invalid_expires_at`, `new_expiry_required`, `expiry_in_past` or `expiry_conflict` (both fields sent). **Response (404):** `not_found`. **Response (409):** `credential_not_inactive`. Audited as `credential.reactivate`.

#### POST /admin/v1/credentials/{credential_id}/restore

Bring an `archived` credential back. The doors its most recent archiving revoked are granted again as new rows (the revoked rows are kept); each comes back with the schedule archiving revoked with it; doors since retired, grants past their own expiry and doors it already holds are skipped. The credential returns to `pending_permission_assignment`, or to `created` if no door came back. Requires `credential.restore` (admin only).

**Response (200):**

```json
{ "ok": true, "credential_id": "550e8400-...", "state": "pending_permission_assignment",
  "restored_doors": ["front"], "skipped_doors": [{"door_id": "lab", "reason": "door_retired"}] }
```

`reason` is `door_retired`, `grant_expired` or `already_held`. **Response (404):** `not_found`. **Response (409):** `credential_not_archived`. Audited as `credential.restore`, and each door given back as `door_grant.granted` (`via: restore`) against that door.

---

### Door Authorizations

A door authorization grants a specific credential access to a specific physical door, through every access control unit on that door. A credential may be authorized on many doors. Authorizations can optionally include an expiry time.

#### GET /admin/v1/doors/{door_id}/grants

List all authorizations for a door (active and revoked). Optional fields (`expires_at`, `revoked_at`, `revoked_by_uuid`) are omitted when unset.

**Response (200):**

```json
{
  "ok": true,
  "grants": [
    {
      "grant_id": 42,
      "credential_id": "550e8400-...",
      "door_id": "door_main",
      "granted_at": "2026-03-01T00:00:00Z",
      "granted_by_uuid": "admin-uuid",
      "expires_at": "2027-01-01T00:00:00Z",
      "revoked_at": "2026-06-01T00:00:00Z",
      "revoked_by_uuid": "admin-uuid",
      "schedule": { "applies": false, "summary": "24/7" }
    }
  ]
}
```

#### POST /admin/v1/doors/{door_id}/grants

Grant a credential access to a door.

**Request:**

```json
{
  "credential_id": "550e8400-...",
  "expires_at": "2027-01-01T00:00:00Z",
  "schedule": {
    "applies": true,
    "days": {
      "mon": { "on": true, "start": "08:00", "duration_minutes": 600 },
      "fri": { "on": true, "start": "22:00", "duration_minutes": 480 }
    }
  }
}
```

`expires_at` and `schedule` are optional; without a schedule the grant opens the door at all hours. A schedule's `days` are keyed `mon` to `sun` (a missing day is off); `start` is ISO 8601 `HH:MM` site time and `duration_minutes` is 1 to 1440. See [Grant schedules](database.md#grant-schedules). Unknown fields and day keys are rejected, never ignored. `granted_by_uuid` is filled automatically from the session. A credential's first door moves it from `created` to `pending_permission_assignment` in the same write. An `inactive` or `archived` credential cannot be given a door. Requires `door_grant.grant`.

**Response (201):**

```json
{ "ok": true, "credential_id": "550e8400-...", "door_id": "door_main" }
```

**Response (400):** `bad_json`, `missing_credential_id`, `invalid_expires_at` or `invalid_schedule`. **Response (403):** `grant_out_of_scope`. **Response (404):** `not_found` (credential) or `door_not_found`. **Response (409):** `authorization_exists` (an active authorization already exists), `credential_inactive`, `credential_archived` or `door_retired`.

#### PUT /admin/v1/doors/{door_id}/grants/{credential_id}/schedule

Replace the schedule on a credential's active grant at a door. The body is a schedule, as in the grant request above; `{"applies": false}` opens the door at all hours again. Requires `door_grant.grant`. Audited as `door_grant.schedule_set`, with the old and new schedule.

**Response (200):**

```json
{
  "ok": true, "credential_id": "550e8400-...", "door_id": "lab",
  "schedule": {
    "applies": true,
    "days": { "mon": { "on": true, "start": "08:00", "duration_minutes": 600, "end": "18:00" } },
    "summary": "Mon 08:00-18:00"
  }
}
```

**Response (400):** `bad_json` or `invalid_schedule`. **Response (403):** `grant_out_of_scope`. **Response (404):** `not_found` (no active grant).

#### DELETE /admin/v1/doors/{door_id}/grants/{credential_id}

Revoke a credential's access to a door. Despite the method, nothing is deleted: the grant row is kept, with `revoked_at_ms`, `revoked_by_uuid` (from the session) and `revoked_reason = 'account'` set, and stays in the door's and credential's history. If it was the last door of a credential that has not scanned yet, the credential goes back to `created`. The route keeps the `DELETE` method for API compatibility. See [Records are kept](database.md#records-are-kept).

**Response (200):**

```json
{ "ok": true, "credential_id": "550e8400-...", "door_id": "door_main", "status": "revoked" }
```

**Response (403):** `grant_out_of_scope` (the session lacks `door_grant.revoke`). **Response (404):** No active authorization found for this credential and door.

#### GET /admin/v1/credentials/{credential_id}/grants

List all door authorizations for a credential.

**Response (200):** Same shape as `GET /admin/v1/doors/{door_id}/grants`.

---

### Access log

Recorded door decisions, newest first. Requires `access_log.list` (seeded for `admin` and `operator`, not `viewer`: the log records where people went). The admin UI shows the same data at `/admin/ui/access-events`, with the same query parameters.

#### GET /admin/v1/access-events

All query parameters are optional and combine with AND:

| Parameter | Meaning |
|---|---|
| `door` | Door ID |
| `module` | Module ID |
| `credential` | Credential UUID. Decisions are attributed to the credential whose credential matched, so a credential's history survives a reissued card |
| `result` | `granted` or `denied` |
| `reason` | One decision reason from the table in `docs/database.md` |
| `since`, `until` | A date (`2026-12-01`), a minute (`2026-12-01T08:30`) or RFC 3339; zone-less values are UTC. `since` is inclusive, `until` exclusive, and a date in `until` includes that whole day |
| `before` | Page cursor: the `next_before` of the previous page |
| `limit` | 1 to 200, default 50 |

A malformed parameter returns `400 invalid_query` with a message naming it.

**Response (200):**

```json
{
  "ok": true,
  "events": [
    {
      "id": 1042,
      "received_at": "2026-12-01T08:31:07.120Z",
      "door_id": "front",
      "door_name": "Front Door",
      "module_id": "ac-a1b2c3d4e5f6",
      "credential_id": "550e8400-e29b-41d4-a716-446655440000",
      "granted": false,
      "reason": "credential_not_authorized"
    }
  ],
  "next_before": "1042"
}
```

`credential_id` is omitted when no enrolled credential matched the card; `door_id` and `door_name` when the module had no door. `next_before` is omitted on the last page. The credential hash is never returned.

---

### Audit log

Changes made through the console and the system's automatic actions, newest first. Read-only: there is no route to edit or delete entries. Requires `audit_log.list` (seeded for `admin`, `operator` and `viewer`). The admin UI shows the same data at `/admin/ui/audit`, and a History panel on each credential, door, module, console account and role page.

#### GET /admin/v1/audit

All query parameters are optional and combine with AND:

| Parameter | Meaning |
|---|---|
| `actor` | Account UUID |
| `action` | One action, such as `door_grant.granted` (the list is `service.AuditActions()`; `docs/security.md` groups them by area) |
| `resource_type`, `resource` | The entry's resource: `credential` (also matches the older `credentials` entries), `door`, `door_grant` (resource is the door), `module`, `admin_user` or `role`, and its ID |
| `subject`, `subject_id` | A History panel's selection: `credential`, `door`, `module`, `admin_user` or `role`, and its ID. Wider than the resource: a credential's History includes door grants naming it, and a door's includes grants on it |
| `result` | `success` or `failure` |
| `since`, `until` | As for the access log: a date, a minute or RFC 3339, UTC; `until` exclusive, a date in `until` includes that day |
| `before` | Page cursor: the `next_before` of the previous page (`<occurred_at_ms>.<id>`) |
| `limit` | 1 to 200, default 50 |

A malformed parameter returns `400 invalid_query` with a message naming it.

**Response (200):**

```json
{
  "ok": true,
  "entries": [
    {
      "id": "0d6b3f5e-6a51-4f4e-9b5e-3e0c1f2a9b10",
      "occurred_at": "2026-12-02T10:15:03.412Z",
      "actor_uuid": "a1b2c3d4-...",
      "actor_type": "admin",
      "actor_username": "olivia",
      "action": "door_grant.granted",
      "resource_type": "door_grant",
      "resource_id": "front",
      "resource_name": "Front Door",
      "credential_id": "550e8400-e29b-41d4-a716-446655440000",
      "result": "success",
      "details": "{\"credential_id\":\"550e8400-...\",\"door_id\":\"front\"}",
      "ip_address": "10.0.0.12:51544"
    }
  ],
  "next_before": "1764670503412.0d6b3f5e-6a51-4f4e-9b5e-3e0c1f2a9b10"
}
```

`details` is the recorded text: JSON for most actions, plain text for some older console-account entries. `credential_id` is set on door grant entries, whose resource is the door. `actor_type` is `system` for automatic actions (expiry, stale capture cleanup), with no actor UUID.

---

### System health

#### GET /admin/v1/health

Requires `module.list` (admin and operator), and an account that has changed its first password. Reports whether access-event audit writes are failing and which modules recently failed request signing.

**Response (200):**

```json
{
  "ok": true,
  "audit": { "consecutive_failures": 0, "total_failures": 0, "last_success": "2026-11-28T12:00:00Z" },
  "integrity": { "errors": 0 },
  "device_auth_failures": []
}
```

`ok` is `false` while access event writes are failing (decisions are still served; those writes are best-effort), and once any record has been found contradicting itself since the server started: `integrity` counts them, with `last_error` and `last_detail` (see [Database: credential lifecycle](database.md#credential-lifecycle-states)). Look in the server log for `ERROR integrity:` lines. `device_auth_failures` lists modules whose requests had a missing or invalid signature, most recent first; the module IDs are as claimed by the unauthenticated requests. The usual cause is an NVS `hmac_secret` that no longer matches `PORTUNUS_HMAC_SECRET`.

### Settings

Console-editable settings, also on the admin UI's Settings page (`/admin/ui/settings`). Viewing requires `settings.view` (admin and operator); changing requires `settings.edit` (admin only). Every change, and every refused one, is audited as `settings.update` with the old and new values.

#### GET /admin/v1/settings

**Response (200):**

```json
{
  "nightly_start_time": "02:00",
  "time_zone": "UTC",
  "last_run": {
    "started": "2026-12-05T02:00:00Z",
    "finished": "2026-12-05T02:03:12Z",
    "incomplete": false,
    "results": { "archive": "" }
  }
}
```

`nightly_start_time` is when the nightly jobs start, `HH:MM` in UTC (the server keeps time in UTC); `02:00` until changed. `last_run` is the last run since the server started (`null` before one); each job's result is `""` on success or its error, and `incomplete` means the run stopped at its 3-hour limit.

#### PUT /admin/v1/settings/nightly-start-time

Body: `{"value": "03:30"}` (24-hour `HH:MM`, UTC). The runner reschedules at once, without a restart. **Response (400):** `invalid_start_time`.

---

### Accounts hold no credential

A console account is a person with a username and password. It is never linked to a credential and opens no door; credentials are cards, and who holds one is known only to the external system that maps credential IDs to people.

---

## Environment Variables

| Variable | Default | Description |
|---|---|---|
| `PORTUNUS_ENV` | `local` | Server profile: `local`, `ci` or `prod` (`dev` is rejected) |
| `PORTUNUS_HTTP_ADDR` | `:8080` | HTTP listen address |
| `PORTUNUS_DB_PATH` | `./data/portunus.db` | SQLite database path |
| `PORTUNUS_TLS_CERT_FILE` | (empty) | PEM certificate for HTTPS |
| `PORTUNUS_TLS_KEY_FILE` | (empty) | PEM private key for HTTPS |
| `PORTUNUS_HMAC_SECRET` | (empty) | HMAC-SHA256 shared secret for device request signing |
| `PORTUNUS_CREDENTIAL_HASH_SECRET` | (empty) | Keyed HMAC-SHA256 secret for credential ID hashing. Required in prod. Generate with `openssl rand -hex 32` |
| `PORTUNUS_ALLOW_ALL` | `false` | Grant all access (dev only; forbidden in prod) |
| `PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH` | `false` | Allow startup without `PORTUNUS_CREDENTIAL_HASH_SECRET` (dev/test only) |
| `PORTUNUS_KNOWN_MODULES` | (empty) | CSV of module IDs for dev seeding |
| `PORTUNUS_HEARTBEAT_RETENTION_DAYS` | `30` | Heartbeat record retention |
| `PORTUNUS_PRUNE_INTERVAL_HOURS` | `6` | Pruner run interval |
| `PORTUNUS_EXPIRY_WORKER_INTERVAL_MINUTES` | `60` | How often the credential expiry worker runs |
| `PORTUNUS_PENDING_TTL_DAYS` | `7` | Days a credential may wait for a door (state `created`) before it is archived (`0` disables) |
| `PORTUNUS_CREDENTIAL_ARCHIVE_AFTER_DAYS` | `7` | Days a credential stays `inactive` before it is archived and its grants revoked (`0` disables) |
| `PORTUNUS_ACCESS_LOG_ARCHIVE_AFTER_DAYS` | `90` | Door events older than this move nightly to the yearly archive (`0` keeps them; else at least `30`) |
| `PORTUNUS_AUDIT_LOG_ARCHIVE_AFTER_DAYS` | `90` | The same for audit entries |
| `PORTUNUS_LOG_ARCHIVE_DIR` | `archive/` beside the DB | Where the yearly archive files are written |
| `PORTUNUS_MODULE_STALE_AFTER_SECONDS` | `120` | Seconds after a module's last contact before the admin dashboard shows it as stale. Firmware sends a heartbeat every 10 s by default. Must be at least `1` |
| `PORTUNUS_GRPC_ADDR` | (empty — disabled) | gRPC listen address (e.g. `:50051`) |

An unset or empty variable takes its default. A variable that is set but malformed stops startup
with an error naming every bad variable: numeric settings must be non-negative whole numbers (`PORTUNUS_MODULE_STALE_AFTER_SECONDS` at least `1`), and
the `ALLOW_*` switches accept only `true`, `false`, `1` or `0` (case-insensitive).

---

## Quick Start (local mode)

```bash
# Start the server (from server/)
PORTUNUS_ENV=local PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH=true go run ./cmd/portunus-server
```

The server seeds a default `door_main` door with a `ac-000000000001` module on it (a stand-in for curl testing; real firmware reports an `ac-…` or `pm-…` chip ID), and creates an `admin` account with a random password written to `initial-admin-password.txt` next to the database (`./data/` by default). The password must be changed before any other admin call works.

```bash
# Log in, change the bootstrap password, log in again
curl -s -c cookies.txt -X POST http://localhost:8080/admin/v1/login \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "<from initial-admin-password.txt>"}' | jq .
curl -s -b cookies.txt -X POST http://localhost:8080/admin/v1/change-password \
  -H "Content-Type: application/json" \
  -d '{"current_password": "<from initial-admin-password.txt>", "new_password": "<new>"}' | jq .
curl -s -c cookies.txt -X POST http://localhost:8080/admin/v1/login \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "<new>"}' | jq .

# Enroll a card, then grant it door_main
CRED=$(curl -s -b cookies.txt -X POST http://localhost:8080/admin/v1/credentials \
  -H "Content-Type: application/json" -d '{"card_uid": "04:A3:2B:1C"}' | jq -r .credential.credential_id)
curl -s -b cookies.txt -X POST http://localhost:8080/admin/v1/doors/door_main/grants \
  -H "Content-Type: application/json" -d "{\"credential_id\": \"$CRED\"}" | jq .

# Simulate the door's access request (no HMAC in local mode): granted, credential_allowed
curl -s -X POST http://localhost:8080/v1/access_request \
  -H "Content-Type: application/json" \
  -d '{"module_id": "ac-000000000001", "card_uid": "04:A3:2B:1C"}' | jq .
```

For browser-based management, navigate to `http://localhost:8080/admin/ui/`.
