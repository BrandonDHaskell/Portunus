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
4. **Member credential hashes** stored as HMAC-SHA256 values in `member_access`
5. **Append-only access audit events** for grant and deny decisions
6. **RBAC roles and permissions** defining what actions admin console users are authorized to perform
7. **Member lifecycle state** including enrollment status, expiry, activation, and door authorization grants
8. **Accounts and server-side sessions** for the session-cookie-based admin API
9. **Admin action audit log** recording every state-changing action performed through the admin API

It is also used by the admin API for module, door, credential, member, and authorization management.

---

## Records are kept

Portunus does not delete records. What looks like removal in the console keeps the row:

| Record | What "removing" it does | Can it be undone? |
|---|---|---|
| Modules | Revoked: the module is never trusted again and its ID can never be commissioned again | No, permanent |
| Doors | Retired: the door's active grants are revoked in the same transaction | No, permanent |
| Members | Archived: `lifecycle_state = 'archived'`, with who and when, and the member's active door grants revoked (marked `member_archived`). The expiry worker also archives members inactive past `PORTUNUS_MEMBER_ARCHIVE_AFTER_DAYS` and members never given a door | Yes: restored by an account with `member.restore`, with the doors its archiving revoked |
| Roles | Archived: the role keeps its name and permissions and cannot be given to an account | Yes, restored from the console |
| Door grants (`door_authorizations`) | Revoked: `revoked_at_ms` and `revoked_by_uuid` are set and the row is kept | No; grant the door again, which adds a new row |
| Accounts (`admin_users`) | Disabled or expired; never deleted | Yes, re-enabled |
| Access events and audit entries | Kept in the main database forever (until [log archiving](log_archive_plan.md) ships) | Not applicable |

Database triggers enforce this for modules, doors and roles (migrations `0030` and `0037`); for members, grants and accounts no code path issues a `DELETE`.

**The one exception is heartbeats.** `module_heartbeats` is telemetry, and `HeartbeatPruner` removes rows older than `PORTUNUS_HEARTBEAT_RETENTION_DAYS` (see [Heartbeat pruning](#heartbeat-pruning)).

**Known deletes still in the code.** Two other paths remove rows today and are tracked for conversion to kept records:

- `sessions`: logout, session revocation and the expired-session sweep delete console session rows.
- `role_permissions`: saving a role's permissions deletes its permission rows and inserts the new set; the change itself is recorded in the audit log.

---

## Schema reference

### `doors`

Represents physical door locations, the thing members are granted access to. A door can exist even if no module is assigned to it yet. Doors are permanent: a door is retired, never deleted, and its ID is never reused (a `BEFORE DELETE` trigger aborts any delete; migration `0030`).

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

Defines named RBAC roles for admin console users. Physical access policy is expressed exclusively through `door_authorizations`, not through roles. Added in migration `0005`; shrunk to console-only in migration `0024`.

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

Three system roles are seeded by migrations `0008` and `0024`: `admin`, `operator`, `viewer`. The `member` and `guest` roles seeded by `0008` were removed by `0024` when members became roleless.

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

### `member_access`

Identity table for members. Members are roleless: what a member can open is expressed exclusively through `door_authorizations` grants. Added in migration `0006`; `role_id` removed and `activated_at_ms` added in migration `0023`; the lifecycle state columns added in migration `0038`.

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `uuid` | TEXT | PRIMARY KEY | Stable member identifier |
| `credential_hash` | BLOB | nullable UNIQUE, CHECK null or length=32 | HMAC-SHA256 of the enrolled credential; null until physical enrollment |
| `lifecycle_state` | TEXT | NOT NULL default `created`, CHECK in `created`, `pending_permission_assignment`, `active`, `inactive`, `archived` | The member's state (see [Member lifecycle states](#member-lifecycle-states)). Added in migration `0038` |
| `inactive_reason` | TEXT | nullable, CHECK null or in `hard_expiry`, `inactivity` | Why the member became inactive; set only while `inactive`. Added in migration `0038` |
| `state_changed_at_ms` | INTEGER | NOT NULL default `0` | When the member entered its current state: the inactivity clock and the archive and stale sweeps count from it. Added in migration `0038` |
| `sponsored_by_uuid` | TEXT | nullable | The member who sponsored this one at a PEU (set when it was enrolled there). Added in migration `0038` |
| `enrolled_at_module_id` | TEXT | nullable | The PEU where the member was enrolled by its sponsor. Added in migration `0038` |
| `status` | TEXT | NOT NULL default `active`, CHECK in `active`, `suspended`, `expired`, `archived` | **Retired by migration `0038`**: keeps the value it held then, and a trigger refuses any write. Read `lifecycle_state` |
| `enabled` | INTEGER | NOT NULL default `1`, CHECK 0/1 | Manual hold, independent of the state: a disabled member is denied everywhere |
| `expires_at_ms` | INTEGER | nullable | Hard expiry, set by an account; null means no expiry |
| `inactivity_limit_days` | INTEGER | nullable, CHECK > 0 | Inactivity window, set by an account; null means no inactivity check (there is no default) |
| `activated_at_ms` | INTEGER | nullable | The member's first successful scan (before migration `0038`: its approval) |
| `last_access_at_ms` | INTEGER | nullable | Updated on every granted access event |
| `created_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |
| `created_by_uuid` | TEXT | nullable | Admin UUID who created the member |
| `promoted_from_uuid` | TEXT | nullable | Reserved; was used for guest-to-member promotion path |
| `provisioning_status` | TEXT | NOT NULL default `active`, CHECK in `pending_authorization`, `active`, `incomplete` | **Retired by migration `0038`**, like `status` |
| `archived_at_ms` | INTEGER | nullable | Set when the member is archived |
| `archived_by_uuid` | TEXT | nullable | Account that archived the member; null when the system archived it |
| `restored_at_ms` | INTEGER | nullable | When an account last restored the member from archived. Added in migration `0039` |
| `restored_by_uuid` | TEXT | nullable | Account that last restored the member. Added in migration `0039` |
| `label` | TEXT | nullable, 1 to 100 characters | Operator's optional name for the member (a name, a badge number). Personal data: archiving can clear it, and the audit log records only that it changed, never its text. Added in migration `0033` |

#### Member lifecycle states

| State | Meaning | Opens doors it holds? |
|---|---|---|
| `created` | Recorded (at a PEU, or by an account), with no active door grant | No: `member_created` |
| `pending_permission_assignment` | Has a door and has not scanned successfully since it got it | Yes |
| `active` | Has scanned successfully | Yes |
| `inactive` | Its hard expiry or inactivity limit passed. Its grants are kept | No: `member_inactive` |
| `archived` | Inactive past `PORTUNUS_MEMBER_ARCHIVE_AFTER_DAYS`, never given a door within `PORTUNUS_PENDING_TTL_DAYS`, or archived by an account. Its grants were revoked (`revoked_reason = 'member_archived'`) | No: `member_archived` |

How a member moves between states:

- **Created to pending:** the first door grant, in the same write as the grant.
- **Pending back to created:** revoking a pending member's last door (by an account, or by retiring the door).
- **Pending to active:** the member's first successful scan, written after the decision; or an account with `member.activate` activating it, which needs at least one active, unexpired door grant. Either way `activated_at_ms` keeps the first activation and the inactivity clock starts again. This is how a new database gets its first sponsor without a scan at a door.
- **Active or pending to inactive:** the expiry worker, when the hard expiry or the inactivity limit passes. The inactivity limit counts from the later of the last scan and entering the state.
- **Inactive to archived:** the expiry worker, after the archive threshold.
- **Created to archived:** the expiry worker, after the stale threshold.
- **Any state to archived:** an account archiving the member.
- **Inactive to pending:** an account with `member.reactivate` reactivating the member. Its grants were kept while it was inactive, and the inactivity clock starts again. If its expiry has passed (always after a hard expiry), the account must choose a new future expiry date, or no expiry.
- **Archived to pending, or to created:** an account with `member.restore` restoring the member. This grants again, as new rows, the doors its most recent archiving revoked: grants with `revoked_reason = 'member_archived'` whose `revoked_at_ms` equals the member's `archived_at_ms`. Retired doors, grants past their own expiry and doors it already holds are skipped. With no door given back, the member returns to `created`. A label cleared at archiving is not recovered.

Each change is in the audit log: `member.state`, `member.expire`, `member.archive`, `member.activate`, `member.reactivate` or `member.restore`, and a `door_auth.granted` entry per door a restore gives back. An inactive or archived member cannot be given a door; it is reactivated or restored first. At a PEU, an `active` member can also sponsor: enrolling a new card (to `created`), or bringing back a member inactive from no recent scans (to `pending_permission_assignment`), audited as `member.sponsor_enroll` or `member.sponsor_reactivate` (see [API: provision_credential](api.md#post-v1provision_credential)).

Migration `0038` mapped existing members:
- `archived` stayed `archived`;
- `expired` became `inactive` (`hard_expiry` if `expires_at_ms` had passed, otherwise `inactivity`);
- approved members became `active` if they held a door and had scanned, `pending_permission_assignment` if they held a door and had never scanned, and `created` without a door;
- unapproved and incomplete captures became `created`;
- `suspended` members (no code ever set that status) kept their mapping with `enabled = 0`.

---

### `door_authorizations`

Records which members may open which physical doors. Access is granted to the door, never to a module, so replacing or revoking the module on a door leaves its grants untouched. Default-deny: no row means no access regardless of member status. Added in migration `0030`, which replaced `module_authorizations` (migration `0007`).

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `authorization_id` | INTEGER | PRIMARY KEY AUTOINCREMENT | Row ID |
| `member_uuid` | TEXT | NOT NULL, FK → `member_access(uuid)` ON DELETE CASCADE | Authorized member |
| `door_id` | TEXT | NOT NULL, FK → `doors(door_id)` | Target door (doors are never deleted) |
| `granted_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |
| `granted_by_uuid` | TEXT | nullable | Admin UUID who created the grant |
| `expires_at_ms` | INTEGER | nullable | Authorization-level expiry; null means no expiry |
| `revoked_at_ms` | INTEGER | nullable | Set on revocation; null means active |
| `revoked_by_uuid` | TEXT | nullable | Admin UUID who revoked the grant |
| `revoked_reason` | TEXT | nullable, CHECK null or in `account`, `member_archived`, `door_retired` | Why the grant was revoked, so a restore can give back exactly the doors archiving took. Null for grants revoked before migration `0038` |

Revoking a grant sets `revoked_at_ms` and keeps the row for audit history. A partial UNIQUE index on `(member_uuid, door_id) WHERE revoked_at_ms IS NULL` enforces one active grant per member per door while allowing historical revoked rows to accumulate. Retiring a door revokes all of its active grants in the same transaction.

The old `time_restriction` column was never enforced, so it was not carried over. Migration `0030` moved each `module_authorizations` row to its module's door, kept one active grant per member and door (no expiry first, then the latest expiry), and recorded active grants that carried a `time_restriction` as revoked so none became unrestricted. Grants on modules without a door were dropped.

---

### `admin_users`

Server operator accounts. Passwords are bcrypt-hashed. Added in migration `0009`; `role_id` and `enabled` added in migration `0011`; `expires_at_ms` and `member_uuid` added in migration `0025`.

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `uuid` | TEXT | PRIMARY KEY | Stable admin identifier |
| `username` | TEXT | NOT NULL UNIQUE | Login name |
| `password_hash` | TEXT | NOT NULL | bcrypt hash |
| `must_change_pw` | INTEGER | NOT NULL default `1`, CHECK 0/1 | Forces password reset on first login |
| `role_id` | TEXT | nullable, FK → `roles(role_id)` | RBAC role; existing users default to `admin` role on upgrade |
| `enabled` | INTEGER | NOT NULL default `1`, CHECK 0/1 | Disabled accounts cannot log in |
| `expires_at_ms` | INTEGER | nullable | Account hard expiry; null means no expiry. Enforced at login and per-request session resolution. The last non-expired admin account is protected from expiry. |
| `member_uuid` | TEXT | nullable, FK → `member_access(uuid)` ON DELETE SET NULL, UNIQUE | Links the account to its holder's own member identity. Used to resolve grant scope for `door_auth.grant_held`. |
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

Records every state-changing action performed through the admin API or by system workers. Added in migration `0013`; rebuilt in migration `0021` to support admin, member, and system actors.

| Column | Type | Constraints | Notes |
|---|---|---|---|
| `id` | TEXT | PRIMARY KEY | Opaque event identifier |
| `occurred_at_ms` | INTEGER | NOT NULL | Unix epoch milliseconds |
| `actor_uuid` | TEXT | nullable | UUID of the actor; no FK constraint (actors may be admins, members, or system) |
| `actor_type` | TEXT | NOT NULL default `system`, CHECK in `admin`, `member`, `system`, `cli` | Actor category. `cli` (migration `0036`) is a host command such as `portunus-server admin reset-password`, with the OS user and host in `details` |
| `action` | TEXT | NOT NULL | Name of the action performed |
| `resource_type` | TEXT | nullable | Category of the affected resource (e.g. `member`, `module`) |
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

Members appear under two resource types: `member` (admin actions, PEU sponsor events, and the expiry worker's per-member `member.expire` entries) and `member_access` (the stale-capture sweep, and `member.expire` entries written before expiries were recorded per member, which hold a count and no member). A door grant (`door_auth.*`) is recorded with `resource_type = 'door_authorization'` and the door as `resource_id`; the member is in `details.member_uuid`.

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
| `member_uuid` | TEXT | nullable, FK → `member_access(uuid)` ON DELETE SET NULL | The member whose credential matched, on grants and denials alike; NULL when no member matched (unknown card, unreadable card, unknown module). Added in migration `0034`. Rows recorded before `0034` were backfilled best effort: see the migration table |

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
- `member_uuid` when the credential matched a member, granted or denied

`AccessEventStore.RecordEvent()` resolves `door_id` from the module’s current assignment in the `modules` table at insert time.

#### Current decision reasons seen in code

The reason string is produced by `AccessService.Decide()` and `AccessService.decideMemberAccess()`, which take every reason from the constants in `service/decision_reasons.go` (`service.DecisionReasons()` lists them all):

| Reason | Condition |
|---|---|
| `unknown_module` | Module not found in registry or not commissioned |
| `module_not_access_point` | The module is a PEU; only access control units open doors |
| `module_unassigned` | The module has no door |
| `door_retired` | The module's door is retired |
| `allow_all` | `AllowAll=true` dev override |
| `invalid_credential_format` | Credential ID did not parse as a colon-hex UID |
| `credential_not_found` | No `member_access` row has this credential hash |
| `member_created` | Member has no door yet (`lifecycle_state = 'created'`) |
| `member_inactive` | Member is inactive: its hard expiry or inactivity limit passed |
| `member_archived` | Member is archived |
| `member_disabled` | Member `enabled=0` |
| `credential_not_authorized` | No `door_authorizations` row for this member + the module's door |
| `authorization_revoked` | Authorization row exists but `revoked_at_ms` is set |
| `authorization_expired` | Authorization `expires_at_ms` is in the past |
| `credential_allowed` | Access granted: member `pending_permission_assignment` or `active`, enabled, authorized on the module's door. A pending member's first grant makes it `active` |
| `member_lookup_error`, `module_lookup_error` | Database error during the member or module lookup; the request fails with an error instead of a decision |
| `service_misconfigured` | `AccessService` not fully wired; `Validate()` was not called before serving traffic |
| `denied` | Defensive default: recorded for a member state the code does not know, and by any path added later without its own reason |

Rows recorded before migration `0038` may also hold `member_pending` (not yet approved), `member_not_provisioned`, `member_suspended` and `member_expired`, which the decision no longer produces.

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

- `modules` and `doors` rows are never deleted (`BEFORE DELETE` triggers abort it, migration `0030`), so their `ON DELETE` actions never fire: `module_heartbeats`, `access_events` and `door_authorizations` history is kept
- `roles` rows are never deleted (`trg_roles_no_delete`, migration `0037`), so the cascade to `role_permissions` never fires
- `member_access` and `admin_users` rows are never deleted (no code path issues the `DELETE`), so the `ON DELETE CASCADE` to `door_authorizations` and `sessions` and the `ON DELETE SET NULL` on `admin_users.member_uuid`, `access_events.member_uuid` are declared but never fire. A member leaving is an archive (see [Records are kept](#records-are-kept)); the actions are kept in the schema only because SQLite cannot change a foreign key without rebuilding the table

---

## Indexes

### Migration `0002` — base indexes

| Index | Table | Columns | Current purpose |
|---|---|---|---|
| `idx_modules_last_seen` | `modules` | `last_seen_at_ms` | Find recently active or stale modules |
| `idx_heartbeats_module_time` | `module_heartbeats` | `module_id, received_at_ms` | Per-module heartbeat history |
| `idx_heartbeats_time` | `module_heartbeats` | `received_at_ms` | Heartbeat retention pruning |
| `idx_access_module_time` | `access_events` | `module_id, received_at_ms` | **Historical**: dropped by the `0016` rebuild of `access_events` and not recreated |
| `idx_access_time` | `access_events` | `received_at_ms` | **Historical**: dropped by the `0016` rebuild; replaced by `idx_access_events_received` (migration `0031`) |

### Migration `0004` — credential rename

Replaced the `cards` indexes dropped with that table. Migration `0016` later dropped the `credentials` table, removing `idx_credentials_last_seen` with it; `idx_access_credential_time` was recreated on the rebuilt `access_events` table in that same migration.

| Index | Table | Columns | Notes |
|---|---|---|---|
| `idx_credentials_last_seen` | `credentials` | `last_seen_at_ms` | **Historical** — dropped when migration `0016` removed the `credentials` table |
| `idx_access_credential_time` | `access_events` | `credential_hash, received_at_ms` | Per-credential audit history — active; recreated in migration `0016` |

### Migration `0031` — access event time index

| Index | Table | Columns | Current purpose |
|---|---|---|---|
| `idx_access_events_received` | `access_events` | `received_at_ms` | Time-range queries: the dashboard's denials in the last 24 hours and the access log |

### Migration `0034` — access log filters

The access log pages newest first by `access_event_id`, the rowid, which SQLite stores as the last column of every index. A single-column index on a filter therefore returns its rows already in page order, without sorting the matches.

| Index | Table | Columns | Current purpose |
|---|---|---|---|
| `idx_access_events_door` | `access_events` | `door_id` | Access log filtered by door; a door's recent activity |
| `idx_access_events_member` | `access_events` | `member_uuid` | Access log filtered by member; a member's recent activity |
| `idx_access_events_module` | `access_events` | `module_id` | Access log filtered by module; a module's recent activity |

### Migration `0005` — RBAC

| Index | Table | Columns | Current purpose |
|---|---|---|---|
| `idx_role_permissions_role` | `role_permissions` | `role_id` | Role permission lookups |

### Migration `0006` — member access (partial indexes)

Migration `0006` created four partial indexes on `member_access.status` and `provisioning_status`. Migration `0038` retired those columns and dropped the indexes; the credential lookup uses the `UNIQUE` index on `credential_hash`.

### Migration `0038` — member lifecycle

| Index | Table | Filter | Columns | Current purpose |
|---|---|---|---|---|
| `idx_member_access_state` | `member_access` | none | `lifecycle_state`, `state_changed_at_ms` | The expiry worker's sweeps, the list of members waiting for a door, and the state filter on the members list |
| `idx_member_access_state_expires` | `member_access` | `lifecycle_state IN ('active', 'pending_permission_assignment') AND expires_at_ms IS NOT NULL` | `expires_at_ms` | Hard-expiry sweep |

### Migration `0007` — module authorizations (partial indexes)

| Index | Table | Filter | Columns | Current purpose |
|---|---|---|---|---|
| `uidx_module_auth_active_grant` | `module_authorizations` | `revoked_at_ms IS NULL` | `member_uuid, module_id` | Enforces one active grant per member per module (UNIQUE) |
| `idx_module_auth_active` | `module_authorizations` | `revoked_at_ms IS NULL` | `module_id, member_uuid` | Fast access-check path: module + member, non-revoked only |
| `idx_module_auth_expires` | `module_authorizations` | `revoked_at_ms IS NULL AND expires_at_ms IS NOT NULL` | `expires_at_ms` | Authorization expiry sweep |

### Migration `0030` — door authorizations (partial indexes)

| Index | Table | Partial condition | Columns | Purpose |
|---|---|---|---|---|
| `uidx_door_auth_active_grant` | `door_authorizations` | `revoked_at_ms IS NULL` | `member_uuid, door_id` | Enforces one active grant per member per door (UNIQUE) |
| `idx_door_auth_active` | `door_authorizations` | `revoked_at_ms IS NULL` | `door_id, member_uuid` | Fast access-check path: door + member, non-revoked only |
| `idx_door_auth_expires` | `door_authorizations` | `revoked_at_ms IS NULL AND expires_at_ms IS NOT NULL` | `expires_at_ms` | Authorization expiry sweep |

The `0007` indexes above were dropped with `module_authorizations` in `0030`.

### Migration `0009` — sessions

| Index | Table | Columns | Current purpose |
|---|---|---|---|
| `idx_sessions_admin_uuid` | `sessions` | `admin_uuid` | Sessions for a given account |
| `idx_sessions_expires` | `sessions` | `expires_at_ms` | Session expiry cleanup |

### Migration `0025` — account superuser fields

| Index | Table | Filter | Columns | Current purpose |
|---|---|---|---|---|
| `uidx_admin_users_member_uuid` | `admin_users` | `member_uuid IS NOT NULL` | `member_uuid` | Enforces one account per linked member identity (UNIQUE) |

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
| `0001` | `0001_init.sql` | Base schema: `doors`, `modules`, `module_heartbeats`, `cards`, `access_events`, `schema_migrations` |
| `0002` | `0002_indexes.sql` | Query and pruning indexes |
| `0003` | `0003_add_free_heap.sql` | Adds `free_heap_bytes` to `module_heartbeats` |
| `0004` | `0004_rename_cards_to_credentials.sql` | Renames `cards` → `credentials` (columns and FK references); renames `card_id_hash` → `credential_hash` in `access_events` |
| `0005` | `0005_roles_rbac.sql` | Adds `roles` and `role_permissions` tables |
| `0006` | `0006_member_access.sql` | Adds `member_access` table with partial indexes for the access-check and expiry-sweep hot paths |
| `0007` | `0007_module_authorizations.sql` | Adds `module_authorizations` table with a partial UNIQUE index over unrevoked rows |
| `0008` | `0008_seed_default_roles.sql` | Seeds five built-in roles: `admin`, `operator`, `viewer`, `member`, `guest` |
| `0009` | `0009_admin_users_sessions.sql` | Adds `admin_users` and `sessions` tables for session-cookie-based admin auth |
| `0010` | `0010_seed_admin_role_permissions.sql` | Seeds 30 named permissions into the `admin` role (some renamed or removed by later migrations) |
| `0011` | `0011_admin_users_add_role.sql` | Adds `role_id` FK and `enabled` column to `admin_users`; backfills existing users to `admin` role |
| `0012` | `0012_seed_operator_viewer_permissions.sql` | Seeds permissions for the `operator` and `viewer` system roles |
| `0013` | `0013_audit_log.sql` | Adds `audit_log` table with four indexes for time, actor, action, and resource queries |
| `0014` | `0014_seed_audit_log_permissions.sql` | Seeds `audit_log.list` permission for `admin`, `operator`, and `viewer` roles |
| `0015` | `0015_clear_credential_hashes.sql` | Clears pre-existing `credential_hash` values in `member_access` that were computed under broken schemes; affected members must re-enroll |
| `0016` | `0016_drop_credentials_table.sql` | Drops the `credentials` table, removes its `credential.*` role permissions rows, and rebuilds `access_events` without the FK to `credentials` |
| `0017` | `0017_admin_user_credentials.sql` | Added `admin_user_credentials` for two-scan operator identification (superseded — dropped in `0018`) |
| `0018` | `0018_drop_admin_user_credentials.sql` | Drops `admin_user_credentials`; operator identification via that table was replaced by the single capture path |
| `0019` | `0019_remove_stale_credential_permissions.sql` | Removes lingering `credential.*` permission rows from `role_permissions` left by migrations `0015`–`0016` |
| `0020` | `0020_module_type.sql` | Adds `module_type` column to `modules` (`access_control_unit` or `provisioning_enrollment_unit`); existing rows default to ACU |
| `0021` | `0021_audit_log_actor.sql` | Rebuilds `audit_log` to add `actor_type` column and remove the FK constraint on `actor_uuid`, supporting admin, member, and system actors |
| `0022` | `0022_retire_member_provision.sql` | Renames `member.provision` → `member.enroll` in `role_permissions`; removes the two-scan operator-enrollment meaning of that permission |
| `0023` | `0023_member_access_roleless.sql` | Removes `role_id` from `member_access`, adds `activated_at_ms`; removes `member.assign_role` from `role_permissions` |
| `0024` | `0024_roles_console_only.sql` | Removes `member` and `guest` seed roles; drops `default_expiry_days` and `default_inactivity_days` from `roles` |
| `0025` | `0025_admin_users_superuser.sql` | Adds `expires_at_ms` and `member_uuid` to `admin_users` with a partial UNIQUE index on `member_uuid` |
| `0026` | `0026_scoped_module_auth_permissions.sql` | Splits `module_auth.grant` → `grant_any` (admin) + `grant_held` (operator); splits `module_auth.revoke` symmetrically |
| `0027` | `0027_reseed_role_permissions.sql` | Compensating migration: re-seeds all `role_permissions` rows wiped by migration `0024`. Root cause: `PRAGMA foreign_keys = OFF` is silently ignored inside a transaction (SQLite constraint), so `DROP TABLE roles` in `0024` executed with FK enforcement on and cascade-deleted all `role_permissions` rows. Seeds admin (28), operator (11), and viewer (8) permissions using `INSERT OR IGNORE` for idempotency. |
| `0028` | `0028_seed_member_edit_permission.sql` | Seeds `member.edit` for `admin` and `operator` (bringing them to 29 and 12), so member policy fields can be edited after activation. |
| `0029` | `0029_heartbeat_health.sql` | Adds `door_closed`, `reader_ok`, `strike_ok` and `dropped_events` to `module_heartbeats` for the heartbeat health fields (proto fields 4 and 9 to 11). |
| `0030` | `0030_door_access_model.sql` | Access is per door: replaces `module_authorizations` with `door_authorizations` (moving grants to each module's door), adds `doors.retired_at_ms`/`retired_by_uuid` and `modules.location`, moves PEUs off doors, renames `module_auth.*` to `door_auth.*` and `door.delete` to `door.retire`, seeds `module.edit`, drops `module.delete`, and adds triggers that make modules and doors permanent. |
| `0031` | `0031_access_events_time_index.sql` | Adds `idx_access_events_received` on `access_events(received_at_ms)`; the `0016` rebuild had left only the per-credential index, so time-range queries scanned the table |
| `0032` | `0032_seed_access_log_permission.sql` | Seeds `access_log.list` for `admin` and `operator` (bringing them to 30 and 13); `viewer` does not get it, since the access log records where people went |
| `0033` | `0033_member_label.sql` | Adds the optional `member_access.label` (1 to 100 characters, checked), so members can be named in lists and logs |
| `0034` | `0034_access_events_member.sql` | Adds `access_events.member_uuid` and indexes on `door_id`, `member_uuid` and `module_id`. Backfills `member_uuid` best effort through members' current credentials, only for events newer than the member's creation: events from a reissued card's old card stay NULL, and a card reassigned to a member who already existed can be misattributed, since there is no credential history. Rows recorded after `0034` are exact |
| `0035` | `0035_audit_log_filter_indexes.sql` | Replaces the single-column `audit_log` indexes from `0021` with `(column, occurred_at_ms, id)` indexes, so the audit log viewer's filtered pages are read in order without sorting |
| `0036` | `0036_audit_log_cli_actor.sql` | Rebuilds `audit_log` to allow `actor_type = 'cli'` for host commands. Nothing references `audit_log`, so the rebuild cannot cascade; every row is copied and the `0035` indexes are recreated |
| `0037` | `0037_role_archive.sql` | Roles are archived, never deleted: adds `roles.archived_at_ms`, `archived_by_uuid`, `restored_at_ms` and `restored_by_uuid`, the role triggers, and renames `role.delete` to `role.archive` in `role_permissions` in place (no row removed, counts unchanged) |
| `0038` | `0038_member_lifecycle.sql` | Member lifecycle states: adds `member_access.lifecycle_state`, `inactive_reason`, `state_changed_at_ms`, `sponsored_by_uuid`, `enrolled_at_module_id` and `door_authorizations.revoked_reason`, maps every member to a state (see [Member lifecycle states](#member-lifecycle-states)), retires `status` and `provisioning_status` with triggers that refuse writes, and replaces their partial indexes. Adds columns rather than rebuilding `member_access`, which other tables reference (see `0024`/`0027`); no row is removed |
| `0039` | `0039_member_restore.sql` | Adds `member_access.restored_at_ms` and `restored_by_uuid`, and seeds `member.reactivate` (admin and operator) and `member.restore` (admin only), bringing admin to 32 permissions and operator to 14 |
| `0040` | `0040_member_activate.sql` | Seeds `member.activate` (admin and operator), bringing admin to 33 permissions and operator to 15. No schema change |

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
- `MemberAccessStore` write methods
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
  m.uuid AS member_uuid,
  hex(m.credential_hash) AS credential_hash,
  m.lifecycle_state,
  datetime(m.created_at_ms / 1000, 'unixepoch') AS created_at,
  datetime(m.last_access_at_ms / 1000, 'unixepoch') AS last_access
FROM member_access m
WHERE m.credential_hash IS NOT NULL
ORDER BY m.created_at_ms DESC;
```

### All members with credential and state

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
FROM member_access m
ORDER BY m.created_at_ms DESC;
```

### Active module authorizations for a member

```sql
SELECT
  ma.authorization_id,
  ma.module_id,
  datetime(ma.granted_at_ms / 1000, 'unixepoch') AS granted_at,
  datetime(ma.expires_at_ms / 1000, 'unixepoch') AS expires_at
FROM module_authorizations ma
WHERE ma.member_uuid = '<member-uuid>'
  AND ma.revoked_at_ms IS NULL
ORDER BY ma.granted_at_ms DESC;
```

### Members waiting for a door

```sql
SELECT
  uuid,
  datetime(state_changed_at_ms / 1000, 'unixepoch') AS waiting_since,
  hex(credential_hash) AS credential_hash
FROM member_access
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
UNION ALL SELECT 'member_access', COUNT(*) FROM member_access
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