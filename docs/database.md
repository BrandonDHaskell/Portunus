# Portunus — Database

Current-state reference for the Portunus server database: schema, migrations, write behavior, retention, and practical operational notes.

**Last updated:** December 2, 2026

---

## Overview

The Portunus server currently uses **SQLite** as its only persistent datastore. The Go server opens the database through the pure-Go `modernc.org/sqlite` driver, creates the parent directory if needed, applies embedded migrations on startup, and in the `local` profile seeds a starter door plus at least one commissioned module (`door-001`, or the IDs in `PORTUNUS_KNOWN_MODULES`).

Default database path:

- `./data/portunus.db` (relative to the server's working directory)
- On the Pi with the documented systemd setup: `/var/lib/portunus/portunus.db` (`PORTUNUS_DB_PATH`), the only directory the hardened unit may write

The following PRAGMAs are applied through the connection DSN every time the database is opened:

- `foreign_keys=ON`
- `journal_mode=WAL`
- `synchronous=NORMAL`
- `busy_timeout=5000`

The connection pool is intentionally constrained to a **single SQLite connection**:

- `MaxOpenConns=1`
- `MaxIdleConns=1`
- `ConnMaxLifetime=0`

This matches the current server design and reduces lock contention in a single-process deployment.

---

## Current database responsibilities

Today the database is responsible for nine main concerns:

1. **Inventory of doors and modules**
2. **Current module snapshot data** such as last seen time, last firmware version, and last RSSI
3. **Append-only heartbeat history**
4. **Credential credential hashes** stored as HMAC-SHA256 values in `credentials`
5. **Append-only access audit events** for grant and deny decisions
6. **RBAC roles and permissions** defining what actions admin console users are authorized to perform
7. **Credential lifecycle state** including enrollment status, expiry, activation, and door authorization grants
8. **Accounts and server-side sessions** for the session-cookie-based admin API
9. **Admin action audit log** recording every state-changing action performed through the admin API

It is also used by the admin API for module, door, credential, credential, and authorization management.

---

## Records are kept

Portunus does not delete records. What looks like removal in the console keeps the row:

| Record | What "removing" it does | Can it be undone? |
|---|---|---|
| Modules | Revoked: the module is never trusted again and its ID can never be commissioned again | No, permanent |
| Doors | Retired: the door's active grants are revoked in the same transaction | No, permanent |
| Credentials | Archived: `lifecycle_state = 'archived'`, with who and when, and the credential's active door grants revoked (marked `credential_archived`). The expiry worker also archives credentials inactive past `PORTUNUS_CREDENTIAL_ARCHIVE_AFTER_DAYS` and credentials never given a door | Yes: restored by an account with `credential.restore`, with the doors its archiving revoked |
| Roles | Archived: the role keeps its name and permissions and cannot be given to an account | Yes, restored from the console |
| Door grants (`door_grants`) | Revoked: `revoked_at_ms` and `revoked_by_uuid` are set and the row is kept | No; grant the door again, which adds a new row |
| Accounts (`admin_users`) | Disabled or expired; never deleted | Yes, re-enabled |
| Access events and audit entries | Kept in the main database forever (until [log archiving](log_archive_plan.md) ships) | Not applicable |

Database triggers enforce this for modules, doors and roles (migrations `0030` and `0037`); for credentials, grants and accounts no code path issues a `DELETE`.

**The one exception is heartbeats.** `module_heartbeats` is telemetry, and `HeartbeatPruner` removes rows older than `PORTUNUS_HEARTBEAT_RETENTION_DAYS` (see [Heartbeat pruning](#heartbeat-pruning)).

**Known deletes still in the code.** Two other paths remove rows today and are tracked for conversion to kept records:

- `sessions`: logout, session revocation and the expired-session sweep delete console session rows.
- `role_permissions`: saving a role's permissions deletes its permission rows and inserts the new set; the change itself is recorded in the audit log.

---

## Schema reference

### `doors`

Represents physical door locations, the thing credentials are granted access to. A door can exist even if no module is assigned to it yet. Doors are permanent: a door is retired, never deleted, and its ID is never reused (a `BEFORE DELETE` trigger aborts any delete; migration `0030`).

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `door_id` | TEXT | PRIMARY KEY | Stable door identifier such as `door_main` |
| `name` | TEXT | NOT NULL | Human-readable door name |
| `location` | TEXT | nullable | Optional freeform location text |
| `created_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |
| `updated_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |
| `retired_at_ms` | INTEGER | nullable | Set when the door is retired; a trigger forbids clearing it. Added in `0030` |
| `retired_by_uuid` | TEXT | nullable | Admin who retired the door. Added in `0030` |

---

### `modules`

Represents access modules known to the server. Modules are permanent: never deleted, a revoke is never undone, and a commissioned module keeps its door and type. Triggers added in migration `0030` abort any statement that would break those rules.

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `module_id` | TEXT | PRIMARY KEY | Must match the device module ID |
| `door_id` | TEXT | FK → `doors(door_id)` ON DELETE SET NULL | The door an access control unit opens, fixed at commissioning; NULL for a PEU or a discovered module |
| `display_name` | TEXT | nullable | Admin-facing label, editable |
| `location` | TEXT | nullable | Human-readable location of a PEU (which has no door), editable. Added in `0030` |
| `enabled` | INTEGER | NOT NULL, default `1`, CHECK 0/1 | Used as part of the “known module” check |
| `commissioned_at_ms` | INTEGER | nullable | Null means not commissioned |
| `revoked_at_ms` | INTEGER | nullable | Null means not revoked |
| `last_seen_at_ms` | INTEGER | nullable | Most recent module activity recorded by the server |
| `last_ip` | TEXT | nullable | Last reported IP string |
| `last_fw_version` | TEXT | nullable | Last reported firmware version |
| `last_wifi_rssi` | INTEGER | nullable | Last reported RSSI |
| `last_strike_unlocked` | INTEGER | nullable, CHECK 0/1 | **Present in schema but not currently populated by the active write path** |
| `module_type` | TEXT | NOT NULL default `access_control_unit`, CHECK in `access_control_unit`, `provisioning_enrollment_unit` | ACU modules make door-unlock decisions; PEU modules drive the capture enrollment path |
| `created_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |
| `updated_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |

#### Current module lifecycle behavior

The current code uses two module creation paths:

- **Admin commissioning path**: `AdminService.CommissionModule()` calls the store's `CommissionModule()`, which promotes a discovered module (one that has reported in, never commissioned or revoked) to `enabled=1`, sets `commissioned_at_ms`, and fixes its `module_type` and `door_id`. There is no way to create a module by typing its ID.
- **Auto-create path for unknown modules**: heartbeat and device “seen” updates call `ensureModule()`, which inserts a minimal row with `enabled=0` and no `commissioned_at_ms` if the module does not already exist.

This means unknown modules are still represented in the database so that heartbeat rows and access audit rows can satisfy foreign key constraints.

#### Current “known module” rule

`DeviceStore.IsKnown()` currently treats a module as known only when all of the following are true:

- `enabled = 1`
- `commissioned_at_ms IS NOT NULL`
- `revoked_at_ms IS NULL`

That is the rule used by the device registry and therefore the access decision path.

#### Module lifecycle states

The admin API derives a `status` field for every module from the same three columns. The mapping is:

| `revoked_at_ms` | `commissioned_at_ms` | `status` |
|---|---|---|
| non-null | any | `revoked` |
| null | null | `discovered` |
| null | non-null | `active` |

- **`discovered`** — the server has seen a heartbeat from this module but an admin has not commissioned it. The device is not trusted; access requests are denied.
- **`active`** — commissioned, enabled, and not revoked. The device is trusted and access decisions are made for its requests.
- **`revoked`** — explicitly revoked by an admin. The device is not trusted regardless of the `enabled` flag, permanently: the ID can never be commissioned again.

This field is computed in `AdminService.deriveModuleStatus()` and returned in all module list and detail responses. It is not stored in the database.

---

### `module_heartbeats`

Append-only heartbeat history from access modules.

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `heartbeat_id` | INTEGER | PRIMARY KEY AUTOINCREMENT | Row ID |
| `module_id` | TEXT | NOT NULL, FK → `modules(module_id)` ON DELETE CASCADE | Reporting module |
| `received_at_ms` | INTEGER | NOT NULL | Server receive time |
| `seq` | INTEGER | nullable | Device sequence number when provided |
| `uptime_ms` | INTEGER | nullable | Stored in milliseconds; derived from firmware `uptime_s` |
| `fw_version` | TEXT | nullable | Firmware version string |
| `wifi_rssi` | INTEGER | nullable | Reported RSSI |
| `strike_unlocked` | INTEGER | nullable, CHECK 0/1 | **Present in schema but not currently written by `HeartbeatStore.UpsertHeartbeat()`** |
| `ip` | TEXT | nullable | Reported IP string |
| `free_heap_bytes` | INTEGER | nullable | Added in migration `0003` |
| `door_closed` | INTEGER | nullable, CHECK 0/1 | Reed switch state; NULL when not reported. Added in migration `0029` |
| `reader_ok` | INTEGER | nullable, CHECK 0/1 | Credential reader health; NULL when not reported. Added in `0029` |
| `strike_ok` | INTEGER | nullable, CHECK 0/1 | Door strike health; NULL when not reported. Added in `0029` |
| `dropped_events` | INTEGER | nullable | Events the module lost to a full queue since boot. Added in `0029` |

#### What the current heartbeat path actually stores

`HeartbeatStore.UpsertHeartbeat()` currently writes:

- `module_id`
- `received_at_ms`
- `seq` when non-zero
- `uptime_ms` when non-zero
- `fw_version`
- `wifi_rssi`
- `ip`
- `free_heap_bytes` when non-zero

It also updates the module snapshot in `modules` with:

- `last_seen_at_ms`
- `last_ip`
- `last_fw_version`
- `last_wifi_rssi`
- `updated_at_ms`

#### Important current limitation

The current heartbeat request type includes fields such as `DoorClosed`, and the schema includes strike-related columns, but the active SQLite heartbeat write path **does not persist door state or strike state today**.

So the schema is slightly ahead of the data actually being written.

---

### `roles`

Defines named RBAC roles for admin console users. Physical access policy is expressed exclusively through `door_grants`, not through roles. Added in migration `0005`; shrunk to console-only in migration `0024`.

Roles are never deleted (migration `0037`). A role that is no longer wanted is archived: it keeps its name and permissions, no account may be given it, and it cannot be changed until it is restored. Triggers enforce this in the database: `trg_roles_no_delete` aborts any `DELETE`; `trg_roles_archive_guard` refuses archiving a system role or one an account holds; `trg_admin_users_role_not_archived_insert` and `_update` refuse giving an account an archived role. Names stay reserved while archived, and the service compares them case-insensitively.

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `role_id` | TEXT | PRIMARY KEY | Stable identifier such as `admin`, `operator`, `viewer` |
| `name` | TEXT | NOT NULL UNIQUE | Human-readable display name |
| `description` | TEXT | nullable | Optional description |
| `is_system` | INTEGER | NOT NULL default `0`, CHECK 0/1 | System roles cannot be changed or archived |
| `created_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |
| `updated_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |
| `archived_at_ms` | INTEGER | nullable | Set while the role is archived; cleared by a restore (migration `0037`) |
| `archived_by_uuid` | TEXT | nullable | Account that last archived the role |
| `restored_at_ms` | INTEGER | nullable | When the role was last restored |
| `restored_by_uuid` | TEXT | nullable | Account that last restored the role |

Three system roles are seeded by migrations `0008` and `0024`: `admin`, `operator`, `viewer`. The `credential` and `guest` roles seeded by `0008` were removed by `0024` when credentials became roleless.

---

### `role_permissions`

Maps roles to named permission constants. Added in migration `0005`.

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `role_id` | TEXT | NOT NULL, FK → `roles(role_id)` ON DELETE CASCADE | Owning role |
| `permission` | TEXT | NOT NULL | Named permission constant |
| `granted_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |

Primary key is `(role_id, permission)`. The `admin` role holds 33 permissions, `operator` 15 and `viewer` 8 (seeded by migration `0010`; updated by migrations `0016`, `0019`, `0022`, `0023`, `0026`, `0027`, `0028`, `0032`, `0037`, `0039` and `0040`). The authoritative list is `permissions.All()` in `server/internal/portunus/permissions`.

Saving a role's permissions replaces its rows: `SetRolePermissions` deletes the role's rows and inserts the new set in one transaction, so `granted_at_ms` is reset for every permission kept. The change itself, with the permissions added and removed, is in the audit log (`role.permissions_set`). This is one of the delete paths listed under [Records are kept](#records-are-kept).

---

### `credentials`

Identity table for credentials. Credentials are roleless: what a credential can open is expressed exclusively through `door_grants` grants. Added in migration `0006`; `role_id` removed and `activated_at_ms` added in migration `0023`; the lifecycle state columns added in migration `0038`.

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `credential_id` | TEXT | PRIMARY KEY | The opaque credential ID (a v4 UUID): the key an external system joins on. Never the card UID or its hash |
| `credential_hash` | BLOB | NOT NULL UNIQUE, CHECK length=32 | `HashCardUID`: HMAC-SHA256 of the card's raw UID. A credential never exists without its card. Never leaves the server |
| `lifecycle_state` | TEXT | NOT NULL default `created`, CHECK in `created`, `pending_permission_assignment`, `active`, `inactive`, `archived` | The credential's state (see [Credential lifecycle states](#credential-lifecycle-states)). Added in migration `0038` |
| `inactive_reason` | TEXT | nullable, CHECK null or in `hard_expiry`, `inactivity` | Why the credential became inactive; set only while `inactive`. Added in migration `0038` |
| `state_changed_at_ms` | INTEGER | NOT NULL default `0` | When the credential entered its current state: the inactivity clock and the archive and stale sweeps count from it. Added in migration `0038` |
| `sponsored_by_credential_id` | TEXT | nullable | The credential who sponsored this one at a PEU (set when it was enrolled there). Added in migration `0038` |
| `enrolled_at_module_id` | TEXT | nullable | The PEU where the credential was enrolled by its sponsor. Added in migration `0038` |
| `status` | TEXT | NOT NULL default `active`, CHECK in `active`, `suspended`, `expired`, `archived` | **Retired by migration `0038`**: keeps the value it held then, and a trigger refuses any write. Read `lifecycle_state` |
| `enabled` | INTEGER | NOT NULL default `1`, CHECK 0/1 | Manual hold, independent of the state: a disabled credential is denied everywhere |
| `expires_at_ms` | INTEGER | nullable | Hard expiry, set by an account; null means no expiry |
| `inactivity_limit_days` | INTEGER | nullable, CHECK > 0 | Inactivity window, set by an account; null means no inactivity check (there is no default) |
| `activated_at_ms` | INTEGER | nullable | The credential's first successful scan (before migration `0038`: its approval) |
| `last_access_at_ms` | INTEGER | nullable | Updated on every granted access event |
| `created_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |
| `created_by_uuid` | TEXT | nullable | Admin UUID who created the credential |
| `promoted_from_uuid` | TEXT | nullable | Reserved; was used for guest-to-credential promotion path |
| `provisioning_status` | TEXT | NOT NULL default `active`, CHECK in `pending_authorization`, `active`, `incomplete` | **Retired by migration `0038`**, like `status` |
| `archived_at_ms` | INTEGER | nullable | Set when the credential is archived |
| `archived_by_uuid` | TEXT | nullable | Account that archived the credential; null when the system archived it |
| `restored_at_ms` | INTEGER | nullable | When an account last restored the credential from archived. Added in migration `0039` |
| `restored_by_uuid` | TEXT | nullable | Account that last restored the credential. Added in migration `0039` |
| `label` | TEXT | nullable, 1 to 100 characters | Operator's optional name for the credential (a name, a badge number). Personal data: archiving can clear it, and the audit log records only that it changed, never its text. Added in migration `0033` |

#### Credential lifecycle states

| State | Meaning | Opens doors it holds? |
|---|---|---|
| `created` | Recorded (at a PEU, or by an account), with no active door grant | No: `credential_created` |
| `pending_permission_assignment` | Has a door and has not scanned successfully since it got it | Yes |
| `active` | Has scanned successfully | Yes |
| `inactive` | Its hard expiry or inactivity limit passed. Its grants are kept | No: `credential_inactive` |
| `archived` | Inactive past `PORTUNUS_CREDENTIAL_ARCHIVE_AFTER_DAYS`, never given a door within `PORTUNUS_PENDING_TTL_DAYS`, or archived by an account. Its grants were revoked (`revoked_reason = 'credential_archived'`) | No: `credential_archived` |

How a credential moves between states:

- **Created to pending:** the first door grant, in the same write as the grant.
- **Pending back to created:** revoking a pending credential's last door (by an account, or by retiring the door).
- **Pending to active:** the credential's first successful scan, written after the decision; or an account with `credential.activate` activating it, which needs at least one active, unexpired door grant. Either way `activated_at_ms` keeps the first activation and the inactivity clock starts again. This is how a new database gets its first sponsor without a scan at a door.
- **Active or pending to inactive:** the expiry worker, when the hard expiry or the inactivity limit passes. The inactivity limit counts from the later of the last scan and entering the state.
- **Inactive to archived:** the expiry worker, after the archive threshold.
- **Created to archived:** the expiry worker, after the stale threshold.
- **Any state to archived:** an account archiving the credential.
- **Inactive to pending:** an account with `credential.reactivate` reactivating the credential. Its grants were kept while it was inactive, and the inactivity clock starts again. If its expiry has passed (always after a hard expiry), the account must choose a new future expiry date, or no expiry.
- **Archived to pending, or to created:** an account with `credential.restore` restoring the credential. This grants again, as new rows, the doors its most recent archiving revoked: grants with `revoked_reason = 'credential_archived'` whose `revoked_at_ms` equals the credential's `archived_at_ms`. Retired doors, grants past their own expiry and doors it already holds are skipped. With no door given back, the credential returns to `created`. A label cleared at archiving is not recovered.

Each change is in the audit log: `credential.state`, `credential.expire`, `credential.archive`, `credential.activate`, `credential.reactivate` or `credential.restore`, and a `door_grant.granted` entry per door a restore gives back. An inactive or archived credential cannot be given a door; it is reactivated or restored first. At a PEU, an `active` credential can also sponsor: enrolling a new card (to `created`), or bringing back a credential inactive from no recent scans (to `pending_permission_assignment`), audited as `credential.sponsor_enroll` or `credential.sponsor_reactivate` (see [API: provision_credential](api.md#post-v1provision_credential)).

Migration `0038` mapped existing credentials:
- `archived` stayed `archived`;
- `expired` became `inactive` (`hard_expiry` if `expires_at_ms` had passed, otherwise `inactivity`);
- approved credentials became `active` if they held a door and had scanned, `pending_permission_assignment` if they held a door and had never scanned, and `created` without a door;
- unapproved and incomplete captures became `created`;
- `suspended` credentials (no code ever set that status) kept their mapping with `enabled = 0`.

---

### `door_grants`

Records which credentials may open which physical doors. Access is granted to the door, never to a module, so replacing or revoking the module on a door leaves its grants untouched. Default-deny: no row means no access regardless of credential status. Added in migration `0030`, which replaced `module_authorizations` (migration `0007`).

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `grant_id` | INTEGER | PRIMARY KEY AUTOINCREMENT | Row ID |
| `credential_id` | TEXT | NOT NULL, FK → `credentials(credential_id)` ON DELETE CASCADE | Authorized credential |
| `door_id` | TEXT | NOT NULL, FK → `doors(door_id)` | Target door (doors are never deleted) |
| `granted_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |
| `granted_by_uuid` | TEXT | nullable | The account that created the grant |
| `granted_by_credential_id` | TEXT | nullable | The sponsor whose grant this copied when it enrolled the credential at a PEU; null when an account granted it |
| `expires_at_ms` | INTEGER | nullable | Authorization-level expiry; null means no expiry |
| `revoked_at_ms` | INTEGER | nullable | Set on revocation; null means active |
| `revoked_by_uuid` | TEXT | nullable | Admin UUID who revoked the grant |
| `revoked_reason` | TEXT | nullable, CHECK null or in `account`, `credential_archived`, `door_retired` | Why the grant was revoked, so a restore can give back exactly the doors archiving took |
| `schedule_applies` | INTEGER | NOT NULL default `0`, CHECK in (0,1) | `0`: the grant opens the door at all hours and the day columns are ignored. `1`: only inside the day windows below |
| `mon` | INTEGER | NOT NULL default `0`, CHECK in (0,1) | Monday is on |
| `mon_start_minute` | INTEGER | nullable, CHECK 0 to 1439 | Monday's window start, minutes after local midnight |
| `mon_duration_minutes` | INTEGER | nullable, CHECK 1 to 1440 | Monday's window length in elapsed minutes |
| `tue` | INTEGER | NOT NULL default `0`, CHECK in (0,1) | Tuesday is on |
| `tue_start_minute` | INTEGER | nullable, CHECK 0 to 1439 | Tuesday's window start, minutes after local midnight |
| `tue_duration_minutes` | INTEGER | nullable, CHECK 1 to 1440 | Tuesday's window length in elapsed minutes |
| `wed` | INTEGER | NOT NULL default `0`, CHECK in (0,1) | Wednesday is on |
| `wed_start_minute` | INTEGER | nullable, CHECK 0 to 1439 | Wednesday's window start, minutes after local midnight |
| `wed_duration_minutes` | INTEGER | nullable, CHECK 1 to 1440 | Wednesday's window length in elapsed minutes |
| `thu` | INTEGER | NOT NULL default `0`, CHECK in (0,1) | Thursday is on |
| `thu_start_minute` | INTEGER | nullable, CHECK 0 to 1439 | Thursday's window start, minutes after local midnight |
| `thu_duration_minutes` | INTEGER | nullable, CHECK 1 to 1440 | Thursday's window length in elapsed minutes |
| `fri` | INTEGER | NOT NULL default `0`, CHECK in (0,1) | Friday is on |
| `fri_start_minute` | INTEGER | nullable, CHECK 0 to 1439 | Friday's window start, minutes after local midnight |
| `fri_duration_minutes` | INTEGER | nullable, CHECK 1 to 1440 | Friday's window length in elapsed minutes |
| `sat` | INTEGER | NOT NULL default `0`, CHECK in (0,1) | Saturday is on |
| `sat_start_minute` | INTEGER | nullable, CHECK 0 to 1439 | Saturday's window start, minutes after local midnight |
| `sat_duration_minutes` | INTEGER | nullable, CHECK 1 to 1440 | Saturday's window length in elapsed minutes |
| `sun` | INTEGER | NOT NULL default `0`, CHECK in (0,1) | Sunday is on |
| `sun_start_minute` | INTEGER | nullable, CHECK 0 to 1439 | Sunday's window start, minutes after local midnight |
| `sun_duration_minutes` | INTEGER | nullable, CHECK 1 to 1440 | Sunday's window length in elapsed minutes |

Revoking a grant sets `revoked_at_ms` and keeps the row for audit history. A partial UNIQUE index on `(credential_id, door_id) WHERE revoked_at_ms IS NULL` enforces one active grant per credential per door while allowing historical revoked rows to accumulate. Retiring a door revokes all of its active grants in the same transaction.

#### Grant schedules

With `schedule_applies = 1`, each day that is on and has both a start and a duration opens one window: from the start, for the duration. Days run Monday to Sunday (ISO 8601 order). A window belongs to the day it starts on, so Monday 22:00 for 480 minutes covers Monday 22:00 to Tuesday 06:00 whatever Tuesday's own setting. There is no stored end time: it is derived. A schedule that applies with no usable day never opens the door (`schedule_empty`); outside every window the decision is `outside_schedule`.

Schedules are read in the site time zone (`PORTUNUS_TIMEZONE`). The duration counts elapsed minutes, so across a daylight saving change a window keeps its length and its wall-clock end moves by an hour. A day's start and duration are kept while the day is off. Restoring an archived credential restores each grant with the schedule archiving revoked with it. The evaluation lives in `internal/portunus/schedule`.

---

### `admin_users`

Server operator accounts. Passwords are bcrypt-hashed. Added in migration `0009`; `role_id` and `enabled` added in migration `0011`; `expires_at_ms` and `credential_id` added in migration `0025`.

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `uuid` | TEXT | PRIMARY KEY | Stable admin identifier |
| `username` | TEXT | NOT NULL UNIQUE | Login name |
| `password_hash` | TEXT | NOT NULL | bcrypt hash |
| `must_change_pw` | INTEGER | NOT NULL default `1`, CHECK 0/1 | Forces password reset on first login |
| `role_id` | TEXT | nullable, FK → `roles(role_id)` | RBAC role; existing users default to `admin` role on upgrade |
| `enabled` | INTEGER | NOT NULL default `1`, CHECK 0/1 | Disabled accounts cannot log in |
| `expires_at_ms` | INTEGER | nullable | Account hard expiry; null means no expiry. Enforced at login and per-request session resolution. The last non-expired admin account is protected from expiry. |
| `credential_id` | TEXT | nullable, FK → `credentials(uuid)` ON DELETE SET NULL, UNIQUE | Links the account to its holder's own credential identity. Used to resolve grant scope for `door_grant.grant_held`. |
| `created_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |
| `updated_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |
| `last_login_at_ms` | INTEGER | nullable | Updated on successful login |

---

### `sessions`

Server-side session store for cookie-based admin authentication. Added in migration `0009`.

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `session_id` | TEXT | PRIMARY KEY | Opaque session token stored in the `portunus_session` cookie |
| `admin_uuid` | TEXT | NOT NULL, FK → `admin_users(uuid)` ON DELETE CASCADE | Owning admin account |
| `created_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |
| `expires_at_ms` | INTEGER | NOT NULL | Session expiry; `DeleteExpiredSessions()` sweeps expired rows |

Session rows are deleted on logout, when an account's password is changed or reset (all its sessions), and by the expired-session sweep. Sign-ins and sign-outs are not kept as session rows; see [Records are kept](#records-are-kept).

---

### `audit_log`

Records every state-changing action performed through the admin API or by system workers. Added in migration `0013`; rebuilt in migration `0021` to support admin, credential, and system actors.

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `id` | TEXT | PRIMARY KEY | Opaque event identifier |
| `occurred_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |
| `actor_uuid` | TEXT | nullable | UUID of the actor; no FK constraint (actors may be admins, credentials, or system) |
| `actor_type` | TEXT | NOT NULL default `system`, CHECK in `admin`, `credential`, `system`, `cli` | Actor category. `cli` (migration `0036`) is a host command such as `portunus-server admin reset-password`, with the OS user and host in `details` |
| `action` | TEXT | NOT NULL | Name of the action performed |
| `resource_type` | TEXT | nullable | Category of the affected resource (e.g. `credential`, `module`) |
| `resource_id` | TEXT | nullable | Identifier of the affected resource |
| `details` | TEXT | nullable | JSON blob with action-specific context such as changed fields or previous values |
| `ip_address` | TEXT | nullable | Client IP address when available |
| `result` | TEXT | NOT NULL, default `success`, CHECK in `success`, `failure` | Whether the action succeeded or was rejected (e.g. denied by RBAC) |

`details` is JSON for most actions; older console-account entries (`admin_user.*`) hold plain text such as `username:role`. Readers must not assume JSON.

The audit log viewer pages newest first on `(occurred_at_ms, id)`. New entries get UUIDv7 ids, which sort by creation time and strictly increase within the server process, so entries written in the same millisecond keep their write order; entries from before that change hold random v4 ids, whose ties are stable but arbitrary. Four indexes, replacing the single-column ones from `0021` in migration `0035`, end in those two columns, so a page filtered by actor, action or resource (or not filtered) is read from its index already in order:

| Index | Columns |
|---|---|
| `idx_audit_log_time` | `occurred_at_ms, id` |
| `idx_audit_log_actor_time` | `actor_uuid, occurred_at_ms, id` |
| `idx_audit_log_action_time` | `action, occurred_at_ms, id` |
| `idx_audit_log_resource_time` | `resource_type, resource_id, occurred_at_ms, id` |

Credentials appear under two resource types: `credential` (admin actions, PEU sponsor events, and the expiry worker's per-credential `credential.expire` entries) and `credentials` (the stale-capture sweep, and `credential.expire` entries written before expiries were recorded per credential, which hold a count and no credential). A door grant (`door_grant.*`) is recorded with `resource_type = 'door_grant'` and the door as `resource_id`; the credential is in `details.credential_id`.

---

### `access_events`

Append-only audit log of access decisions.

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `access_event_id` | INTEGER | PRIMARY KEY AUTOINCREMENT | Row ID |
| `module_id` | TEXT | NOT NULL, FK → `modules(module_id)` ON DELETE CASCADE | Reporting module |
| `door_id` | TEXT | FK → `doors(door_id)` ON DELETE SET NULL | Resolved from the module’s current door assignment at write time |
| `received_at_ms` | INTEGER | NOT NULL | Server-side event time |
| `requested_at_ms` | INTEGER | nullable | Optional device-reported timestamp when parseable |
| `door_closed` | INTEGER | nullable, CHECK 0/1 | Door state from the access request when provided |
| `credential_hash` | BLOB | nullable, no FK (audit column only), CHECK null or length=32 | HMAC-SHA256 of the credential ID used in the request; kept for audit history — the FK to the dropped `credentials` table was removed in migration `0016` |
| `decision_granted` | INTEGER | NOT NULL, CHECK 0/1 | Grant/deny flag |
| `decision_reason` | TEXT | NOT NULL | Reason string from the decision path |
| `policy_version` | INTEGER | nullable | Present in schema but not currently written by `AccessEventStore` |
| `decided_at_ms` | INTEGER | NOT NULL | Server-side decision time |
| `credential_id` | TEXT | nullable, FK → `credentials(uuid)` ON DELETE SET NULL | The credential whose credential matched, on grants and denials alike; NULL when no credential matched (unknown card, unreadable card, unknown module). Added in migration `0034`. Rows recorded before `0034` were backfilled best effort: see the migration table |

#### What the current access path records

`AccessService.recordEvent()` currently records:

- `module_id`
- `received_at_ms`
- `requested_at_ms` when the device timestamp parses successfully
- `door_closed` when provided
- HMAC-SHA256 `credential_hash`
- `decision_granted`
- `decision_reason`
- `decided_at_ms`
- `credential_id` when the credential matched a credential, granted or denied

`AccessEventStore.RecordEvent()` resolves `door_id` from the module’s current assignment in the `modules` table at insert time.

#### Current decision reasons seen in code

The reason string is produced by `AccessService.Decide()` and `AccessService.decideCredential()`, which take every reason from the constants in `service/decision_reasons.go` (`service.DecisionReasons()` lists them all):

| Reason | Condition |
|---|---|
| `unknown_module` | Module not found in registry or not commissioned |
| `module_not_access_point` | The module is a PEU; only access control units open doors |
| `module_unassigned` | The module has no door |
| `door_retired` | The module's door is retired |
| `allow_all` | `AllowAll=true` dev override |
| `invalid_credential_format` | Credential ID did not parse as a colon-hex UID |
| `credential_not_found` | No `credentials` row has this credential hash |
| `credential_created` | Credential has no door yet (`lifecycle_state = 'created'`) |
| `credential_inactive` | Credential is inactive: its hard expiry or inactivity limit passed |
| `credential_archived` | Credential is archived |
| `credential_disabled` | Credential `enabled=0` |
| `credential_not_authorized` | No `door_grants` row for this credential + the module's door |
| `authorization_revoked` | Authorization row exists but `revoked_at_ms` is set |
| `authorization_expired` | Authorization `expires_at_ms` is in the past |
| `schedule_empty` | The grant's schedule applies but no day opens a window |
| `outside_schedule` | The grant's schedule has windows and none covers the scan, read in the site time zone |
| `credential_allowed` | Access granted: credential `pending_permission_assignment` or `active`, enabled, authorized on the module's door. A pending credential's first grant makes it `active` |
| `credential_lookup_error`, `module_lookup_error` | Database error during the credential or module lookup; the request fails with an error instead of a decision |
| `service_misconfigured` | `AccessService` not fully wired; `Validate()` was not called before serving traffic |
| `denied` | Defensive default: recorded for a credential state the code does not know, and by any path added later without its own reason |

Rows recorded before migration `0038` may also hold `credential_pending` (not yet approved), `credential_not_provisioned`, `credential_suspended` and `credential_expired`, which the decision no longer produces.

---

### `schema_migrations`

Tracks applied schema migrations.

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `version` | INTEGER | PRIMARY KEY | Migration version |
| `applied_at_ms` | INTEGER | NOT NULL | Application time in Unix epoch milliseconds |

This table is created by `db.Migrate()` before versioned migrations are applied.

---

## Foreign key behavior

Current foreign key behavior in the schema:

- `modules` and `doors` rows are never deleted (`BEFORE DELETE` triggers abort it, migration `0030`), so their `ON DELETE` actions never fire: `module_heartbeats`, `access_events` and `door_grants` history is kept
- `roles` rows are never deleted (`trg_roles_no_delete`, migration `0037`), so the cascade to `role_permissions` never fires
- `credentials` and `admin_users` rows are never deleted (no code path issues the `DELETE`), so the `ON DELETE CASCADE` to `door_grants` and `sessions` and the `ON DELETE SET NULL` on `admin_users.credential_id`, `access_events.credential_id` are declared but never fire. A credential leaving is an archive (see [Records are kept](#records-are-kept)); the actions are kept in the schema only because SQLite cannot change a foreign key without rebuilding the table

---

## Indexes

| Index | Table | Filter | Columns | Purpose |
|---|---|---|---|---|
| `idx_modules_last_seen` | `modules` | none | `last_seen_at_ms` | Find recently active or stale modules |
| `idx_heartbeats_module_time` | `module_heartbeats` | none | `module_id, received_at_ms` | Per-module heartbeat history |
| `idx_heartbeats_time` | `module_heartbeats` | none | `received_at_ms` | Heartbeat retention pruning |
| `idx_access_credential_time` | `access_events` | none | `credential_hash, received_at_ms` | Per-credential access history |
| `idx_access_events_received` | `access_events` | none | `received_at_ms` | Time-range queries: the dashboard's denials in the last 24 hours and the access log |
| `idx_access_events_door` | `access_events` | none | `door_id` | Access log filtered by door; a door's recent activity |
| `idx_access_events_credential` | `access_events` | none | `credential_id` | Access log filtered by credential; a credential's recent activity |
| `idx_access_events_module` | `access_events` | none | `module_id` | Access log filtered by module; a module's recent activity |
| `idx_role_permissions_role` | `role_permissions` | none | `role_id` | Role permission lookups |
| `idx_credential_access_state` | `credentials` | none | `lifecycle_state, state_changed_at_ms` | The expiry worker's sweeps, the list of credentials waiting for a door, and the state filter on the credentials list |
| `idx_credential_access_state_expires` | `credentials` | `lifecycle_state IN ('active', 'pending_permission_assignment') AND expires_at_ms IS NOT NULL` | `expires_at_ms` | Hard-expiry sweep |
| `uidx_door_grant_active_grant` | `door_grants` | `revoked_at_ms IS NULL` | `credential_id, door_id` | One active grant per credential per door (UNIQUE) |
| `idx_door_grant_active` | `door_grants` | `revoked_at_ms IS NULL` | `door_id, credential_id` | Fast access-check path: door + credential, non-revoked only |
| `idx_door_grant_expires` | `door_grants` | `revoked_at_ms IS NULL AND expires_at_ms IS NOT NULL` | `expires_at_ms` | Authorization expiry sweep |
| `idx_sessions_admin_uuid` | `sessions` | none | `admin_uuid` | Sessions for a given account |
| `idx_sessions_expires` | `sessions` | none | `expires_at_ms` | Session expiry cleanup |
| `uidx_admin_users_credential_uuid` | `admin_users` | `credential_id IS NOT NULL` | `credential_id` | One account per linked credential (UNIQUE) |
| `idx_audit_log_*` | `audit_log` | none | `(column, occurred_at_ms, id)` | The audit log viewer's filtered pages, read in order without sorting |

The access log pages newest first by `access_event_id`, the rowid, which SQLite stores as the last column of every index. A single-column index on a filter therefore returns its rows already in page order, without sorting the matches.

The credential lookup uses the `UNIQUE` index on `credentials.credential_hash`.

---

## Migration system

Migrations live in:

- `server/internal/db/migrations/`

They are embedded into the server binary with Go `embed` and applied at startup by `db.Migrate()`.

Current migration naming convention:

- `NNNN_description.sql`

Current flow:

1. Compare the versions recorded in `schema_migrations` with the embedded files (`db.CheckSchema`)
2. **Refuse to start** if the database records a version the binary does not embed (`ErrSchemaUnknown`): a newer server migrated it, so this binary is a downgrade, or it is not a Portunus database. Nothing is changed
3. Ensure `schema_migrations` exists
4. Apply each pending migration, in version order, inside its own transaction, logging `db: applying migration NNNN_name.sql`
5. Insert the applied version into `schema_migrations`

If a migration fails, the transaction is rolled back and server startup fails.

Offline tools (the `admin reset-password` command) open the database with `db.OpenExisting` instead: it never creates the file or its directory, opens SQLite without create (`mode=rw`), and refuses unless the schema is exactly the binary's latest, with no pending and no unknown versions.

### Current migrations

| Version | File | Purpose |
|---|---|---|
| `0001` | `0001_baseline.sql` | The whole schema, the default console roles (`admin`, `operator`, `viewer`) and their permissions. Replaces migrations `0001` to `0040`, which built the same schema step by step; the database starts fresh (see [Credential model plan](credential_model_plan.md)). A database migrated by the old chain records versions this binary does not know, so the server refuses it: recreate it |

### Current compatibility note

The migration system is **forward-only** in practice. The current migration set only adds schema and does not implement rollback scripts.

---

## Write behavior

### Serialized write worker

Most runtime database writes are intentionally funneled through `db.Worker`, which executes transaction closures sequentially on a buffered job channel.

This is the current pattern used by:

- `HeartbeatStore.UpsertHeartbeat()`
- `HeartbeatStore.PruneOlderThan()`
- `AccessEventStore.RecordEvent()`
- `ModuleAdminStore` write methods
- `DeviceStore.MarkSeen()`
- `CredentialStore` write methods
- `ModuleAuthorizationStore` write methods
- `AdminUserStore` write methods
- `SessionStore` write methods

This design reduces SQLite write contention and keeps multi-step writes grouped inside explicit transactions.

### Important current exceptions

Not every write in the codebase uses the worker.

1. **`db.SeedDev()` writes directly** during startup seeding in local mode before normal request handling begins.
2. Reads query the shared `*sql.DB` directly.

So the most accurate statement for the current codebase is:

> Portunus serializes nearly all runtime writes through a single worker. `db.SeedDev()` writes directly during startup before normal request handling begins.

### Current worker semantics

`Worker.Do()` enqueues a job and waits for the result, but it uses the caller’s context when beginning and executing the transaction. That means context cancellation can still cause the queued or running write to fail.

The code comments describe the intent clearly, but the exact behavior is determined by the same context passed into `BeginTx()` and the transaction work itself.

---

## Local seeding behavior

When `PORTUNUS_ENV=local`, the server calls `db.SeedDev()` on startup.

Current local seeding does the following:

- Ensures a starter door exists:
  - `door_id = 'door_main'`
  - `name = 'Main Door'`
  - `location = 'Dev'`
- Creates at least one commissioned module assigned to `door_main` (insert only: an existing row is never changed)
- If `PORTUNUS_KNOWN_MODULES` is empty, it seeds a default module:
  - `door-001`

This is useful for local development and smoke testing, but it should not be treated as production provisioning behavior.

---

## Heartbeat pruning

Heartbeat retention is implemented by `HeartbeatPruner`, which periodically deletes old rows from `module_heartbeats`.

Current environment variables:

| Variable | Default | Meaning |
|---|---|---|
| `PORTUNUS_HEARTBEAT_RETENTION_DAYS` | `30` | Number of days of heartbeat history to keep; `0` disables pruning |
| `PORTUNUS_PRUNE_INTERVAL_HOURS` | `6` | How often the pruner runs |

Current behavior:

- Runs an immediate prune on startup
- Runs on a repeating timer after that
- Deletes rows where `received_at_ms` is older than the computed cutoff
- Logs how many rows were deleted when the count is non-zero

Heartbeats are the only records Portunus removes. `access_events` and `audit_log` are kept in the main database forever; moving old rows to an archive file, without losing any, is planned in the [log archiving plan](log_archive_plan.md).

---

## Timestamp conventions

All timestamps are stored as **Unix epoch milliseconds** in SQLite `INTEGER` columns.

This is the current convention across the schema and matches the Go server’s store layer.

Important details from the current implementation:

- `received_at_ms` values are always generated by the server
- `requested_at_ms` in `access_events` is optional and only stored when the device timestamp parses as RFC3339 or RFC3339Nano
- `decided_at_ms` is generated by the server
- For access events, `received_at_ms` and `decided_at_ms` are currently usually the same moment because `AccessService.recordEvent()` uses the server decision time for both
- For heartbeat rows, the firmware’s `uptime_s` is converted to `uptime_ms`

---

## Current backup guidance

SQLite WAL mode creates companion files next to the main database file:

- `portunus.db-wal`
- `portunus.db-shm`

Do not delete these while the server is running. Always back up using the methods below so that WAL state is safely flushed into the backup copy.

### Online backup with `sqlite3` (recommended)

Install the CLI once on the Pi (`sudo apt install sqlite3`). The `.backup` command produces a consistent single-file copy while the server is running. Run the commands below as root (or as the `portunus` user), since `/var/lib/portunus` belongs to the service user. `task deploy:server` also snapshots the database into `/var/lib/portunus/backups/pre-deploy-*` before every deploy.

```bash
sqlite3 /var/lib/portunus/portunus.db ".backup '/var/lib/portunus/backups/portunus-$(date +%Y%m%d-%H%M%S).db'"
```

### Offline backup

If the server is stopped, a plain copy is safe:

```bash
cp /var/lib/portunus/portunus.db /var/lib/portunus/backups/portunus-$(date +%Y%m%d-%H%M%S).db
```

### Automated daily backups on a Raspberry Pi

Create a backup script at `/opt/portunus/scripts/backup-db.sh`:

```bash
#!/usr/bin/env bash
set -euo pipefail

DB_PATH="/var/lib/portunus/portunus.db"
BACKUP_DIR="/var/lib/portunus/backups"
KEEP_DAYS=30

mkdir -p "$BACKUP_DIR"

BACKUP_FILE="$BACKUP_DIR/portunus-$(date +%Y%m%d-%H%M%S).db"
sqlite3 "$DB_PATH" ".backup '$BACKUP_FILE'"

# Verify the backup is not corrupt before rotating old copies.
if sqlite3 "$BACKUP_FILE" "PRAGMA integrity_check;" | grep -q "^ok$"; then
    # Remove backups older than KEEP_DAYS days.
    find "$BACKUP_DIR" -name "portunus-*.db" -mtime "+$KEEP_DAYS" -delete
    echo "Backup OK: $BACKUP_FILE"
else
    echo "ERROR: integrity check failed on $BACKUP_FILE" >&2
    rm -f "$BACKUP_FILE"
    exit 1
fi
```

Make it executable:

```bash
sudo chmod 755 /opt/portunus/scripts/backup-db.sh
```

Add a cron entry to root's crontab to run it daily at 03:00:

```bash
sudo crontab -e
```

```
0 3 * * * /opt/portunus/scripts/backup-db.sh >> /var/log/portunus-backup.log 2>&1
```

### Backup rotation

The script above keeps 30 days of backups and deletes older copies automatically. Adjust `KEEP_DAYS` to match your retention requirements. At roughly 1–5 MB per database on a typical deployment, 30 daily copies requires minimal storage.

### Backup verification

The script runs `PRAGMA integrity_check` on every backup before rotating old copies. You can also verify any backup manually:

```bash
sqlite3 /var/lib/portunus/backups/portunus-20260429-030001.db "PRAGMA integrity_check;"
# Expected output: ok
```

A result other than `ok` means the backup file is corrupt and should not be used for restore.

### Restore

1. Stop the server: `sudo systemctl stop portunus-server`
2. Copy the backup over the live database, owned by the service user:
   ```bash
   sudo install -o portunus -g portunus -m 600 /var/lib/portunus/backups/portunus-<timestamp>.db /var/lib/portunus/portunus.db
   ```
3. Remove stale WAL files if present:
   ```bash
   sudo rm -f /var/lib/portunus/portunus.db-wal /var/lib/portunus/portunus.db-shm
   ```
4. Restart the server: `sudo systemctl start portunus-server`

On startup, the server applies any pending embedded migrations that were added after the backup was taken. Restoring a backup older than the running binary is fine. An older binary refuses to start against a newer schema (one with migrations it does not embed), since some migrations drop or rebuild tables. To undo a deploy, `task deploy:server:rollback RESTORE_DB=1` restores the binary and its pre-deploy snapshot together.

---

## Useful queries

These queries are intended for read-only inspection with `sqlite3`.

### Module status overview

```sql
SELECT
  module_id,
  display_name,
  CASE
    WHEN revoked_at_ms IS NOT NULL THEN 'revoked'
    WHEN commissioned_at_ms IS NULL THEN 'discovered'
    ELSE 'active'
  END AS status,
  datetime(last_seen_at_ms / 1000, 'unixepoch') AS last_seen,
  last_ip,
  last_fw_version,
  last_wifi_rssi
FROM modules
ORDER BY last_seen_at_ms DESC;
```

### Recent access events

```sql
SELECT
  datetime(received_at_ms / 1000, 'unixepoch') AS time,
  module_id,
  CASE decision_granted WHEN 1 THEN 'GRANTED' ELSE 'DENIED' END AS decision,
  decision_reason,
  hex(credential_hash) AS credential_hash,
  door_id
FROM access_events
ORDER BY received_at_ms DESC
LIMIT 50;
```

### Access events for a specific module

```sql
SELECT
  datetime(received_at_ms / 1000, 'unixepoch') AS time,
  CASE decision_granted WHEN 1 THEN 'GRANTED' ELSE 'DENIED' END AS decision,
  decision_reason,
  hex(credential_hash) AS credential_hash
FROM access_events
WHERE module_id = 'door-001'
ORDER BY received_at_ms DESC;
```

### Access events for a specific credential hash

```sql
SELECT
  datetime(received_at_ms / 1000, 'unixepoch') AS time,
  module_id,
  CASE decision_granted WHEN 1 THEN 'GRANTED' ELSE 'DENIED' END AS decision,
  decision_reason
FROM access_events
WHERE credential_hash = X'<64-char-hex-hash>'
ORDER BY received_at_ms DESC;
```

### Registered credentials

```sql
SELECT
  m.uuid AS credential_id,
  hex(m.credential_hash) AS credential_hash,
  m.lifecycle_state,
  datetime(m.created_at_ms / 1000, 'unixepoch') AS created_at,
  datetime(m.last_access_at_ms / 1000, 'unixepoch') AS last_access
FROM credentials m
WHERE m.credential_hash IS NOT NULL
ORDER BY m.created_at_ms DESC;
```

### All credentials with credential and state

```sql
SELECT
  m.uuid,
  m.lifecycle_state,
  m.inactive_reason,
  m.enabled,
  CASE WHEN m.credential_hash IS NULL THEN 'not enrolled' ELSE 'enrolled' END AS credential_status,
  datetime(m.activated_at_ms / 1000, 'unixepoch') AS activated_at,
  datetime(m.last_access_at_ms / 1000, 'unixepoch') AS last_access,
  datetime(m.expires_at_ms / 1000, 'unixepoch') AS expires_at
FROM credentials m
ORDER BY m.created_at_ms DESC;
```

### Active module authorizations for a credential

```sql
SELECT
  ma.grant_id,
  ma.module_id,
  datetime(ma.granted_at_ms / 1000, 'unixepoch') AS granted_at,
  datetime(ma.expires_at_ms / 1000, 'unixepoch') AS expires_at
FROM module_authorizations ma
WHERE ma.credential_id = '<credential-uuid>'
  AND ma.revoked_at_ms IS NULL
ORDER BY ma.granted_at_ms DESC;
```

### Credentials waiting for a door

```sql
SELECT
  uuid,
  datetime(state_changed_at_ms / 1000, 'unixepoch') AS waiting_since,
  hex(credential_hash) AS credential_hash
FROM credentials
WHERE lifecycle_state = 'created'
ORDER BY created_at_ms ASC;
```

### Heartbeat history for one module

```sql
SELECT
  datetime(received_at_ms / 1000, 'unixepoch') AS time,
  seq,
  uptime_ms / 1000 AS uptime_seconds,
  fw_version,
  wifi_rssi,
  ip,
  free_heap_bytes
FROM module_heartbeats
WHERE module_id = 'door-001'
ORDER BY received_at_ms DESC
LIMIT 20;
```

### Modules not seen recently

```sql
SELECT
  module_id,
  display_name,
  datetime(last_seen_at_ms / 1000, 'unixepoch') AS last_seen,
  (strftime('%s', 'now') * 1000 - last_seen_at_ms) / 1000 AS seconds_ago
FROM modules
WHERE last_seen_at_ms IS NOT NULL
  AND last_seen_at_ms < (strftime('%s', 'now') * 1000 - 300000)
ORDER BY last_seen_at_ms ASC;
```

### Row counts by table

```sql
SELECT 'doors' AS table_name, COUNT(*) AS rows FROM doors
UNION ALL SELECT 'modules', COUNT(*) FROM modules
UNION ALL SELECT 'module_heartbeats', COUNT(*) FROM module_heartbeats
UNION ALL SELECT 'access_events', COUNT(*) FROM access_events
UNION ALL SELECT 'roles', COUNT(*) FROM roles
UNION ALL SELECT 'role_permissions', COUNT(*) FROM role_permissions
UNION ALL SELECT 'credentials', COUNT(*) FROM credentials
UNION ALL SELECT 'module_authorizations', COUNT(*) FROM module_authorizations
UNION ALL SELECT 'admin_users', COUNT(*) FROM admin_users
UNION ALL SELECT 'sessions', COUNT(*) FROM sessions
UNION ALL SELECT 'audit_log', COUNT(*) FROM audit_log
UNION ALL SELECT 'schema_migrations', COUNT(*) FROM schema_migrations;
```

---

## File location notes

By default, the current server uses:

- `./data/portunus.db`

That path can be overridden with:

- `PORTUNUS_DB_PATH`

The server creates the parent directory automatically if it does not exist.