# Portunus: API Reference

## Overview

The Portunus server exposes:

- **Device API** over gRPC (`PortunusService`, see [gRPC API](#grpc-api)), which is what current firmware uses, and the same three operations over HTTP/1.1 (`/v1/*`). Authenticated with HMAC-SHA256 request signing. The HTTP endpoints accept JSON or protobuf (`application/x-protobuf`).
- **Admin API** (`/admin/v1/*`): used by administrators to manage modules, doors, members, and authorizations. Authenticated via session cookie. JSON only.

An **Admin UI** is also available at `/admin/ui/` for browser-based management.

---

## Authentication

### Device endpoints (HMAC)

When `PORTUNUS_HMAC_SECRET` is set (always in `prod`), every `POST` to `/v1/*` must include an `X-Portunus-Sig` header containing `HMAC-SHA256(secret, request_body)` hex-encoded. The server rejects requests with missing or invalid signatures with HTTP 401.

Access requests must also carry a 16-byte `nonce` and a `requested_at` timestamp. The server rejects a reused nonce, or a timestamp missing or more than 60 seconds from its clock, with HTTP 401 (`missing_nonce` or `replay`). It signs its decision: the response carries `X-Portunus-Sig` over `access_resp|{module_id}|{credential_id}|{nonce_hex}|{1 or 0}`, and firmware treats a missing or wrong signature as a deny. See [Security: request authentication](security.md#request-authentication-with-hmac-sha256).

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
  "module_id": "door-001",
  "firmware_version": "0.1.0",
  "uptime_s": 3600,
  "free_heap_bytes": 180000,
  "sequence": 42,
  "ip": "192.168.1.50",
  "rssi_dbm": -45,
  "door_closed": true,
  "reader_ok": true,
  "strike_ok": true,
  "dropped_events": 0
}
```

`door_closed`, `reader_ok` and `strike_ok` are optional (omitted when the module lacks that hardware); `dropped_events` counts events lost to a full queue since boot.

**Response (200):**

```json
{
  "ok": true,
  "known": true,
  "module_id": "door-001",
  "server_time": "2026-03-23T12:00:00Z"
}
```

`known` is `true` when the module is commissioned, enabled, and not revoked.

### POST /v1/access_request

Credential tap event: the module sends the credential UID and receives a grant/deny decision.

**Request body:**

```json
{
  "module_id": "door-001",
  "credential_id": "04:A3:2B:1C",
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
  "module_id": "door-001",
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
  "module_id": "door-001",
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
3. Member access + module authorization path (production, when member stores are configured):
   - Parse the colon-separated UID; if malformed → deny with `invalid_credential_format`.
   - Hash the raw UID bytes (`HashCredentialID`), look up the member in `member_access`.
   - If not found → deny with `credential_not_found`.
   - If member status is not `active` → deny with `member_<status>` (`member_suspended`, `member_expired`, `member_archived`).
   - If member `enabled=false` → deny with `member_disabled`.
   - If the member is still awaiting approval → deny with `member_pending` (`member_not_provisioned` for any other non-active provisioning state).
   - Look up the authorization for this member and module.
   - If none found → deny with `credential_not_authorized`.
   - If authorization is revoked → deny with `authorization_revoked`.
   - If authorization is expired → deny with `authorization_expired`.
   - Otherwise → grant with `credential_allowed`.

A store failure during the lookup returns an error (HTTP 500 / gRPC `Internal`), never a grant.

### POST /v1/provision_credential

Used by PROVISIONING_CONSOLE firmware variant to enroll a new credential on the server (capture path).

The firmware sends `module_id` and **`credential_uid`** (proto field 5): the raw UID bytes of the new member's card. The module must be a commissioned provisioning console (`module_type` `provisioning_enrollment_unit`).

The server hashes the UID with `HashCredentialID` (the same keyed HMAC-SHA256 the door lookup uses) and creates a `member_access` row with `provisioning_status = 'pending_authorization'`. An admin approves it with [`POST /admin/v1/members/{member_uuid}/approve`](#post-adminv1membersmember_uuidapprove) or in the console.

Fields 1, 3, 4, 6 and 7 (`operator_uuid`, `credential_hash`, `role_id`, `operator_credential_uid`, `provision_mode`) are reserved; they belonged to the retired two-scan flow.

---

## gRPC API

Current firmware uses this API, not the HTTP device endpoints. Enable it with `PORTUNUS_GRPC_ADDR` (for example `:50051`); it uses the same TLS cert and key as HTTPS (firmware requires TLS). Service `portunus.v1.PortunusService` (`proto/portunus/v1/portunus.proto`):

| RPC | Request | Response | Same as |
|---|---|---|---|
| `SendHeartbeat` | `HeartbeatRequest` | `HeartbeatResponse` | `POST /v1/heartbeat` |
| `RequestAccess` | `AccessRequest` | `AccessResponse` | `POST /v1/access_request` |
| `ProvisionCredential` | `ProvisionCredentialRequest` | `ProvisionCredentialResponse` | `POST /v1/provision_credential` |

The messages carry the same fields as the HTTP bodies above; both transports call the same service layer, so decisions and reasons are identical.

- **Request signing:** when HMAC is enabled, each call carries `x-portunus-sig` metadata: hex `HMAC-SHA256(secret, projection)`, where the projection is `heartbeat|{module_id}|{sequence}`, `access|{module_id}|{credential_id}|{nonce_hex}|{requested_at}` or `provision|{module_id}|{hex(credential_uid)}`. The golden vectors in `proto/testdata/hmac_vectors.txt` pin these formats on both sides.
- **Response signing:** `RequestAccess` returns the decision signature in the `x-portunus-sig` trailer, over the same `access_resp|...` projection as HTTP.
- **Errors:** a missing or bad signature, a missing nonce or a replayed request returns `Unauthenticated`; a malformed `module_id`, `credential_id` or `credential_uid` returns `InvalidArgument`; `ProvisionCredential` from an unregistered module returns `NotFound`; store failures return `Internal`.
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

### Session management

#### POST /admin/v1/login

Authenticate as an admin user. Returns a session cookie.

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

On success, the server sets `Set-Cookie: portunus_session=<token>; HttpOnly; SameSite=Strict` (with the `Secure` flag when TLS is enabled). Include this cookie in all subsequent admin requests.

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

#### POST /admin/v1/modules

Commission (register) an access module. If the module row already exists from a prior heartbeat, it is promoted to commissioned status.

**Request:**

```json
{
  "module_id": "door-001",
  "door_id": "door_main",
  "display_name": "Main entrance",
  "module_type": "access_control_unit"
}
```

`door_id` is required for every module, including provisioning consoles, and the door must already exist. `module_type` is `access_control_unit` (the default, a door) or `provisioning_enrollment_unit` (a provisioning console; `ProvisionCredential` accepts only those).

**Response (201):**

```json
{
  "ok": true,
  "module": {
    "module_id": "door-001",
    "door_id": "door_main",
    "display_name": "Main entrance",
    "module_type": "access_control_unit",
    "status": "active",
    "enabled": true,
    "commissioned": true,
    "commissioned_at": "2026-03-23T12:00:00Z",
    "created_at": "2026-03-23T12:00:00Z"
  }
}
```

**Response (400):** `bad_json`, `missing_module_id`, `module_door_required` or `door_not_found`.

#### GET /admin/v1/modules

List all modules.

**Response (200):**

```json
{
  "ok": true,
  "modules": [
    {
      "module_id": "door-001",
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

`status` is `discovered` (seen in a heartbeat or request but never commissioned), `active` or `revoked`; revoked modules also carry `revoked_at`.

#### GET /admin/v1/modules/{module_id}

Get details for a single module.

**Response (200):** Same shape as one entry in the list above.

**Response (404):** Module not found.

#### POST /admin/v1/modules/{module_id}/revoke

Revoke a module (sets `enabled=0`, records `revoked_at`). The module will receive `known=false` on subsequent heartbeats and access requests.

**Response (200):**

```json
{ "ok": true, "module_id": "door-001", "status": "revoked" }
```

**Response (404):** module not found.

#### DELETE /admin/v1/modules/{module_id}

Permanently delete a module and its associated heartbeat/access records (via CASCADE).

**Response (200):**

```json
{ "ok": true, "module_id": "door-001", "deleted": true }
```

**Response (404):** module not found.

---

### Doors

#### POST /admin/v1/doors

Register a door. Upserts if the `door_id` already exists.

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
    "created_at": "2026-03-23T12:00:00Z"
  }
}
```

#### GET /admin/v1/doors

List all doors.

#### DELETE /admin/v1/doors/{door_id}

Delete a door. Modules referencing this door will have their `door_id` set to NULL (via `ON DELETE SET NULL`).

---

### Members

Members represent physical people enrolled in the access system. A member has a lifecycle status, optionally a credential (RFID UID hash), and per-module authorizations; members have no role (roles apply only to admin console accounts).

Member records are created in two ways:
- **Admin-provisioned:** `POST /admin/v1/members` creates the member directly.
- **Console-provisioned:** A PROVISIONING_CONSOLE firmware device submits a credential and the server creates a pending member. An admin then reviews and grants authorizations via the pending queue.

#### GET /admin/v1/members

List all members.

**Response (200):**

```json
{
  "ok": true,
  "members": [
    {
      "uuid": "550e8400-e29b-41d4-a716-446655440000",
      "credential_hash": "a1b2c3d4e5f6ab78…",
      "status": "active",
      "enabled": true,
      "provisioning_status": "active",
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

`credential_hash` is an 8-byte (16 hex character) prefix followed by `…`: enough to cross-reference without exposing the full hash. Archived members also carry `archived_at` and `archived_by_uuid`.

#### GET /admin/v1/members/pending

List members provisioned via a PROVISIONING_CONSOLE that are awaiting authorization assignment. Ordered oldest-first (FIFO).

**Response (200):** Same shape as `GET /admin/v1/members`.

#### GET /admin/v1/members/{member_uuid}

Get a single member record.

**Response (200):**

```json
{
  "ok": true,
  "member": { "...same fields as list..." }
}
```

**Response (404):** Member not found.

#### POST /admin/v1/members

Create a new member. The member starts with `provisioning_status: pending_authorization` and opens no door until it is approved (see [approve](#post-adminv1membersmember_uuidapprove)). Both request fields are optional; send `{}` for none.

**Request:**

```json
{
  "expires_at": "2027-01-01T00:00:00Z",
  "inactivity_limit_days": 90
}
```

`expires_at` (RFC 3339) and `inactivity_limit_days` are optional. Omit for no hard deadline or inactivity policy.

**Response (201):**

```json
{
  "ok": true,
  "member": {
    "uuid": "550e8400-e29b-41d4-a716-446655440000",
    "status": "active",
    "enabled": true,
    "provisioning_status": "pending_authorization",
    "created_at": "2026-04-22T10:00:00Z"
  }
}
```

**Response (400):** invalid JSON or `expires_at` not RFC 3339.

#### POST /admin/v1/members/{member_uuid}/credential

Attach a credential to a member by supplying the raw RFID UID. The server hashes it with HMAC-SHA256 before storing, producing the same hash as the provisioning-console enrollment path.

**Request:**

```json
{
  "credential_id": "04:A3:2B:1C"
}
```

**Response (200):**

```json
{ "ok": true, "member_uuid": "550e8400-..." }
```

**Response (404):** Member not found.

**Response (409):** The credential is already assigned to another member (active, pending, or inactive — the specific conflict is described in the error code).

#### POST /admin/v1/members/{member_uuid}/approve

Approve a pending member (created by the admin API or captured by a provisioning console). Approval applies the expiry and inactivity policy and sets `activated_at`; only then can the member be granted module authorizations and open doors.

**Request:**

```json
{ "inactivity_limit_days": 90, "expires_at": "2027-01-01T00:00:00Z" }
```

`inactivity_limit_days` is required; `expires_at` (RFC 3339) is optional.

**Response (200):**

```json
{ "ok": true, "member_uuid": "550e8400-..." }
```

**Response (400):** `missing_inactivity_limit` or `invalid_expires_at`. **Response (404):** member not found. **Response (409):** `not_pending`, the member is not awaiting approval.

#### POST /admin/v1/members/{member_uuid}/disable

Disable a member. The member record is retained but `enabled` is set to `false`. Access requests for this member's credential will be denied with `member_disabled`.

**Response (200):**

```json
{ "ok": true, "member_uuid": "550e8400-...", "enabled": false }
```

#### POST /admin/v1/members/{member_uuid}/archive

Archive a member. Sets `status` to `archived` and records `archived_at` and `archived_by_uuid` from the session. Archived members cannot be re-activated — provision a new member if access needs to be restored.

**Response (200):**

```json
{ "ok": true, "member_uuid": "550e8400-...", "status": "archived" }
```

---

### Module Authorizations

A module authorization grants a specific member access to a specific module. A member may be authorized on multiple modules. Authorizations can optionally include an expiry time and a time-restriction policy.

#### GET /admin/v1/modules/{module_id}/authorizations

List all authorizations for a module (active and revoked). Optional fields (`expires_at`, `revoked_at`, `revoked_by_uuid`, `time_restriction`) are omitted when unset.

**Response (200):**

```json
{
  "ok": true,
  "authorizations": [
    {
      "authorization_id": 42,
      "member_uuid": "550e8400-...",
      "module_id": "door-001",
      "granted_at": "2026-03-01T00:00:00Z",
      "granted_by_uuid": "admin-uuid",
      "expires_at": "2027-01-01T00:00:00Z",
      "revoked_at": "2026-06-01T00:00:00Z",
      "revoked_by_uuid": "admin-uuid"
    }
  ]
}
```

#### POST /admin/v1/modules/{module_id}/authorizations

Grant a member access to a module.

**Request:**

```json
{
  "member_uuid": "550e8400-...",
  "expires_at": "2027-01-01T00:00:00Z",
  "time_restriction": null
}
```

`expires_at` and `time_restriction` are optional. `granted_by_uuid` is filled automatically from the session. The member must be approved first. An admin holding only `module_auth.grant_held` (the `operator` role) can grant only modules its own linked member currently holds (see [Security: grant-scoping model](security.md#grant-scoping-model)).

**Response (201):**

```json
{ "ok": true, "member_uuid": "550e8400-...", "module_id": "door-001" }
```

**Response (400):** `bad_json`, `missing_member_uuid` or `invalid_expires_at`. **Response (403):** `grant_out_of_scope`. **Response (404):** member or module not found. **Response (409):** `authorization_exists` (an active authorization already exists) or `member_not_approved`.

#### DELETE /admin/v1/modules/{module_id}/authorizations/{member_uuid}

Revoke a member's access to a module. Records `revoked_at` and `revoked_by_uuid` from the session.

**Response (200):**

```json
{ "ok": true, "member_uuid": "550e8400-...", "module_id": "door-001", "status": "revoked" }
```

**Response (403):** `grant_out_of_scope` (scoped revoke, as for grants). **Response (404):** No active authorization found for this member and module.

#### GET /admin/v1/members/{member_uuid}/authorizations

List all module authorizations for a member.

**Response (200):** Same shape as `GET /admin/v1/modules/{module_id}/authorizations`.

---

### System health

#### GET /admin/v1/health

Requires a session. Reports whether access-event audit writes are failing and which modules recently failed request signing.

**Response (200):**

```json
{
  "ok": true,
  "audit": { "consecutive_failures": 0, "total_failures": 0, "last_success": "2026-11-28T12:00:00Z" },
  "device_auth_failures": []
}
```

`ok` is `false` while audit writes are failing (decisions are still served; audit writes are best-effort). `device_auth_failures` lists modules whose requests had a missing or invalid signature, most recent first; the module IDs are as claimed by the unauthenticated requests. The usual cause is an NVS `hmac_secret` that no longer matches `PORTUNUS_HMAC_SECRET`.

---

### Admin User Badge Link

An admin user may be linked to a member identity via `member_uuid` in `admin_users`. This link is used to resolve grant scope for `module_auth.grant_held`; it does not involve RFID badge registration on the admin account itself.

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
| `PORTUNUS_EXPIRY_WORKER_INTERVAL_MINUTES` | `60` | How often the member expiry worker runs |
| `PORTUNUS_PENDING_TTL_DAYS` | `7` | Days before an unapproved capture is archived (`0` disables) |
| `PORTUNUS_GRPC_ADDR` | (empty — disabled) | gRPC listen address (e.g. `:50051`) |

An unset or empty variable takes its default. A variable that is set but malformed stops startup
with an error naming every bad variable: numeric settings must be non-negative whole numbers, and
the `ALLOW_*` switches accept only `true`, `false`, `1` or `0` (case-insensitive).

---

## Quick Start (local mode)

```bash
# Start the server (from server/)
PORTUNUS_ENV=local PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH=true go run ./cmd/portunus-server
```

The server seeds a default `door-001` module and `door_main` door, and creates an `admin` account with a random password written to `initial-admin-password.txt` next to the database (`./data/` by default). The password must be changed before any other admin call works.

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

# Enroll a card: create a member, attach the UID, approve, grant door-001
UUID=$(curl -s -b cookies.txt -X POST http://localhost:8080/admin/v1/members \
  -H "Content-Type: application/json" -d '{}' | jq -r .member.uuid)
curl -s -b cookies.txt -X POST http://localhost:8080/admin/v1/members/$UUID/credential \
  -H "Content-Type: application/json" -d '{"credential_id": "04:A3:2B:1C"}' | jq .
curl -s -b cookies.txt -X POST http://localhost:8080/admin/v1/members/$UUID/approve \
  -H "Content-Type: application/json" -d '{"inactivity_limit_days": 90}' | jq .
curl -s -b cookies.txt -X POST http://localhost:8080/admin/v1/modules/door-001/authorizations \
  -H "Content-Type: application/json" -d "{\"member_uuid\": \"$UUID\"}" | jq .

# Simulate the door's access request (no HMAC in local mode): granted, credential_allowed
curl -s -X POST http://localhost:8080/v1/access_request \
  -H "Content-Type: application/json" \
  -d '{"module_id": "door-001", "credential_id": "04:A3:2B:1C"}' | jq .
```

For browser-based management, navigate to `http://localhost:8080/admin/ui/`.
