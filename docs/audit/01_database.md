# Audit 01: Database

Status: draft for review, 2026-12-02. Branch `docs/system-audit`, base `main` at `59e2691`.

State after the credential model reset, and the phase that fixes each finding: [remediation plan](remediation_plan.md#finding-tracker).

This audit describes the Portunus SQLite database as it exists today, derived from a
freshly migrated database and the Go code that reads and writes it. Migration history
was not used as a source. Project docs were treated as claims and compared at the end
(see [Docs drift](#docs-drift)). Rules extracted here feed [business_rules.md](business_rules.md).

Severity scale: **critical** (door can open for someone who should be denied, or audit
can be silently lost at scale), **high** (a stated rule is not enforced, with a real
window), **medium** (integrity, traceability or availability gap needing a fix),
**low** (hardening or hygiene), **info** (observation, no action required).

## Contents

- [Method and evidence](#method-and-evidence)
- [Findings summary](#findings-summary)
- [1. Domain and intent](#1-domain-and-intent)
- [2. Business logic and integrity](#2-business-logic-and-integrity)
- [3. Record keeping and lifecycle](#3-record-keeping-and-lifecycle)
- [4. Security and hardening](#4-security-and-hardening)
- [5. Operations and performance](#5-operations-and-performance)
- [Docs drift](#docs-drift)
- [Not done in this pass](#not-done-in-this-pass)

## Method and evidence

| Step | What was run | Result |
|------|--------------|--------|
| Materialize schema | `go build ./cmd/portunus-server`, then run once with `PORTUNUS_ENV=local`, allow-all off, a random `PORTUNUS_CREDENTIAL_HASH_SECRET`, `PORTUNUS_DB_PATH` in a scratch dir; stopped after 8 s | 40 migrations applied, dev seed ran, first admin bootstrapped |
| Dump schema | `sqlite3 -readonly portunus.db .schema`, `sqlite_master` listing, file pragmas, `integrity_check`, `foreign_key_check` | 13 tables, 21 explicit indexes, 11 triggers, no views; `integrity_check=ok`, no FK violations |
| Effective engine settings | Throwaway test calling `db.Open` (the server's own DSN) and reading pragmas, `sqlite_version()`, `compile_options`, `load_extension` | See [5.1](#51-engine-configuration-as-the-server-runs-it). The `sqlite3` CLI reports different defaults (for example `secure_delete=1`), so only the in-process values are used here |
| Query inventory | Every SQL statement in `server/internal/portunus/store/sqlite/*.go`, `internal/db/*.go`; grep for SQL elsewhere | SQL exists only in the store layer, `db/migrate.go` and `db/seed_dev.go`. The one other hit (`httpapi/server.go:184`) is an HTTP route pattern, not SQL |
| Query plans | `EXPLAIN QUERY PLAN` on the access-decision reads, list pages, sweeps | See [5.3](#53-query-plans-on-hot-paths) |
| Write-path deadlock check | Script scanning every `writer.Do` closure for reads through the pool instead of `tx` | None found |
| Race suite | `task test:server:race` | All packages pass (`httpapi` 259 s, `service` 119 s, `store/sqlite` 40 s) |
| Behavior probes | Throwaway service test (`TestZZAuditProbe`, deleted after the run) against the real migrations | Results cited as **P1** to **P6** below |

Tool versions: Go per `server/go.mod` (Go 1.26), `modernc.org/sqlite v1.63.0` embedding
SQLite 3.54.1.

Probe results (P1 to P6), all on an in-memory database with production migrations:

| Probe | Action | Observed |
|-------|--------|----------|
| P1 | Active member with door grant; set member `expires_at_ms` one hour in the past; call `AccessService.Decide` before the expiry worker runs | `granted=true reason=credential_allowed` |
| P2 | Archive member (revokes `door-1`), archive again, then restore | 2nd archive returns no doors; restore returns `restored=[] state=created` |
| P3 | `AttachCredential` a second card to a member that already has one | No error; old card now `credential_not_found`; audit entry has no details |
| P4 | `AttachCredential` to an archived member | No error |
| P5 | Raw SQL: `UPDATE`/`DELETE` on `audit_log` and `access_events`; `DELETE` on `member_access` and `admin_users`; insert permission `root.everything`; set `lifecycle_state='inactive'` with null reason | All succeed; deleting the member cascaded its grants to zero |
| P6 | `DeviceStore.MarkSeen` with a 100,000-character module ID, then try to delete it | Row created; delete refused by `trg_modules_no_delete` |

## Findings summary

| ID | Severity | Finding |
|----|----------|---------|
| [DB-BL-01](#db-bl-01-high-member-expiry-is-not-enforced-at-decision-time) | high | Member hard expiry and inactivity limit are not checked at decision time; access continues until the next expiry sweep (default up to 60 min) |
| [DB-REC-01](#db-rec-01-medium-evidence-tables-are-mutable) | medium | `audit_log` and `access_events` are append-only by convention only; the database allows update and delete, and there is no tamper evidence |
| [DB-BL-02](#db-bl-02-medium-re-archiving-destroys-restorable-grants) | medium | Archiving an already-archived member is accepted and silently destroys what a restore would give back |
| [DB-SEC-01](#db-sec-01-medium-session-tokens-stored-in-plaintext) | medium | Session tokens are stored in plaintext; anyone who reads the DB file, WAL or a backup can take over a live console session |
| [DB-SEC-02](#db-sec-02-medium-unknown-module-ids-create-permanent-rows) | medium | Any request naming an unknown module ID creates a permanent, undeletable `modules` row with no length limit |
| [DB-BL-03](#db-bl-03-medium-last-admin-guard-is-check-then-act) | medium | Last-administrator protection counts admins outside the write transaction (check-then-act race) |
| [DB-OPS-01](#db-ops-01-medium-door-decision-scans-all-grants) | medium | The access decision's grant lookup is a full table scan plus sort on `door_authorizations` |
| [DB-OPS-02](#db-ops-02-medium-single-connection-couples-door-latency-to-console-load) | medium | One connection serves every read and write: admin list pages and sweeps queue door decisions behind them |
| [DB-INT-01](#db-int-01-medium-lifecycle-rules-live-only-in-go) | medium | Member lifecycle transitions and state invariants are enforced only in Go |
| [DB-INT-02](#db-int-02-medium-credential-binding-rules-are-incomplete) | medium | Credential binding rules are incomplete: silent card replacement, attach to archived members, archived cards locked forever |
| [DB-INT-03](#db-int-03-low-no-delete-guard-on-members-accounts-and-grants) | low | Deletes of members, accounts and grants are not blocked by the database, unlike modules, doors and roles |
| [DB-INT-04](#db-int-04-low-pre-transaction-checks-toctou) | low | State checks for grants, commissioning and role changes run before the write transaction (TOCTOU); outcomes fail closed |
| [DB-INT-05](#db-int-05-low-rbac-data-has-no-db-guard) | low | RBAC data has no DB-level guard: permission strings are free text, admin-role immutability is Go-only, and replacing a role's permissions re-stamps every `granted_at_ms` |
| [DB-REC-02](#db-rec-02-low-evidence-grows-without-bound) | low | Access events and audit entries grow without bound; the archive job is designed but not implemented |
| [DB-REC-03](#db-rec-03-low-audit-details-have-no-contract) | low | Audit `details` has no enforced shape; before/after values exist for some actions only |
| [DB-OPS-03](#db-ops-03-low-durability-on-power-loss) | low | `synchronous=NORMAL` can lose the last committed access events and audit entries on power loss |
| [DB-SEC-03](#db-sec-03-low-secure_delete-off) | low | `secure_delete` is off: deleted session tokens and pruned telemetry stay in free pages |
| [DB-OPS-04](#db-ops-04-low-applied-migrations-are-not-checksummed) | low | Migration runner does not checksum applied migrations |
| [DB-OPS-05](#db-ops-05-low-backup-story) | low | Backups are manual, undocumented as to retention, and carry live session tokens |
| [DB-INT-06](#db-int-06-info-dead-columns) | info | Dead columns: `member_access.status`, `provisioning_status`, `promoted_from_uuid` |
| [DB-SEC-04](#db-sec-04-info-controls-confirmed-working) | info | Positive controls confirmed: no SQL injection surface, extensions disabled, file modes 0700/0600, credential hashes keyed |

---

## 1. Domain and intent

### 1.1 What the database models

The schema models one site's physical access control. Grouped by purpose:

| Area | Tables | Real-world meaning |
|------|--------|--------------------|
| Physical plant | `doors`, `modules` | A door is a place that can be opened. A module is one ESP32 board. A module is either an access control unit (ACU, bound to one door) or a provisioning enrollment unit (PEU, bound to a location, no door) |
| People and cards | `member_access` | A member is a person (optionally labelled) holding at most one RFID card, stored as a 32-byte keyed hash, never the UID |
| Permission to enter | `door_authorizations` | A grant lets a member open a door, optionally until a time. Grants are revoked, never deleted, and carry the reason (`account`, `member_archived`, `door_retired`) |
| Console operators | `admin_users`, `roles`, `role_permissions`, `sessions` | Accounts with bcrypt passwords, one role each, server-side sessions. An account can be linked to one member |
| Evidence | `access_events`, `audit_log` | Every door decision (grant or deny with reason), and every administrative or system change |
| Telemetry | `module_heartbeats` (+ `modules.last_*` snapshot) | Device health samples, pruned after 30 days |
| Schema control | `schema_migrations` | Which embedded migrations have been applied |

Seeded reference data: three system roles (`admin` 33 permissions, `operator` 15,
`viewer` 8). The local profile also seeds door `door_main` and a commissioned module
`door-001`.

### 1.2 Workflows the schema supports

1. **Module discovery and commissioning.** A device that reports in gets a `modules`
   row (`enabled=0`, uncommissioned) via `ensureModule` (`store/sqlite/ensure_module.go:16`).
   An account commissions it onto a door (ACU) or location (PEU). Replacement commissions
   a discovered module and revokes the old one in one transaction
   (`module_admin_store.go:81`). Revocation and door binding are permanent (triggers).
2. **Member lifecycle.** `created` (no doors) to `pending_permission_assignment`
   (first grant) to `active` (first granted scan or `member.activate`) to `inactive`
   (hard expiry or inactivity, by the expiry worker) to `archived` (account action or
   worker). Restore and reactivate return a member to an earlier state.
3. **Enrollment.** An account attaches a card hash, or an active member sponsors a new
   card at a PEU (`CreateSponsoredMember`, `member_access_store.go:50`).
4. **Door decision.** Look up module binding, look up member by card hash, check
   member state and `enabled`, look up the latest grant for (member, door), write an
   `access_events` row, and on grant update `last_access_at_ms`.
5. **Console administration.** Login creates a session; each request re-resolves the
   session, account, and role permissions from the database.

### 1.3 Read patterns

| Pattern | Frequency | Query |
|---------|-----------|-------|
| Door decision | Every card tap | `modules`+`doors` by PK; `member_access` by `credential_hash` (unique index); latest `door_authorizations` for (member, door) |
| Heartbeat | Per module, periodic | `modules` by PK, insert `module_heartbeats`, update `modules` snapshot |
| Session resolve | Every console request | `sessions` by PK, `admin_users` by PK, `role_permissions` by role |
| Console lists | On demand | `ListMembers`, `ListModules`, `ListDoors` unpaged; access log and audit log paged by keyset |
| Sweeps | Hourly (expiry), 6-hourly (heartbeat prune), hourly (sessions) | Range scans on state, expiry, and time indexes |

---

## 2. Business logic and integrity

### 2.1 Enforced-by matrix

What the database itself guarantees versus what only Go code guarantees. "DB" means a
constraint or trigger; "Go" means service or store code; "none" means nothing.

| Rule | DB | Go | Evidence |
|------|----|----|----------|
| Module never deleted | trigger | n/a | `trg_modules_no_delete` |
| Module revocation permanent | trigger | yes | `trg_modules_revoke_permanent`; `module_admin_store.go:173` |
| Commissioned module keeps door and type | trigger | yes | `trg_modules_binding_fixed` |
| Module type matches ID prefix (`ac-`/`pm-`) | none | yes | `service/admin_service.go:72,170`; DB CHECK only lists the two types |
| Only chip-form IDs (`^(ac\|pm)-[0-9a-f]{12}$`) commissioned | none | yes | `admin_service.go:72`; dev seed commissions `door-001` directly (`db/seed_dev.go:303`) |
| ACU needs an existing, non-retired door; PEU needs location, no door | none | yes (pre-tx) | `admin_service.go:188-209` |
| Door never deleted; retirement permanent | trigger | yes | `trg_doors_no_delete`, `trg_doors_retire_permanent` |
| Door with an active module cannot retire | none | yes (in tx) | `module_admin_store.go:293` |
| Door/module IDs never reused | PK + no-delete triggers | yes | `module_admin_store.go:227` |
| At most one active grant per (member, door) | partial unique index | yes | `uidx_door_auth_active_grant` |
| Grant only to non-archived, non-inactive member and non-retired door | none | yes (pre-tx) | `door_authorization_service.go:90-120` |
| One card per member, one member per card | `UNIQUE(credential_hash)`, single column | partial | see DB-INT-02 |
| Card hash is 32 bytes | CHECK | yes | `member_access.credential_hash` CHECK |
| Member state is one of five values | CHECK | yes | `lifecycle_state` CHECK |
| Allowed state transitions | none | yes | DB-INT-01 |
| `inactive_reason` set iff state is `inactive` | none | yes | P5 |
| Member hard expiry / inactivity denies access | none | **sweeper only** | DB-BL-01 |
| Legacy `status`/`provisioning_status` frozen | trigger | n/a | `trg_member_access_old_status_*` |
| Role never deleted; system or held role not archived; archived role not assignable | triggers | yes | `trg_roles_*`, `trg_admin_users_role_not_archived_*` |
| Admin role's permissions immutable | none | yes | `role_service.go:290` |
| Permission strings come from a known catalog | none | indirect (subset of caller's) | `role_service.go:296`; P5 |
| At least one enabled, unexpired admin | none | yes (racy) | DB-BL-03 |
| Account never deleted | none | yes (no code path) | P5 |
| Member never deleted | none | yes (no code path) | P5 |
| Audit and access events immutable | none | yes (no code path) | DB-REC-01 |
| Referential integrity of entities | FKs, `foreign_keys=ON` per connection | n/a | `db/open.go:39` |
| Actor columns point at real accounts | none (no FK) | n/a | info: intentional, actors outlive nothing since accounts are never deleted |

### Findings

#### DB-BL-01 (high): Member expiry is not enforced at decision time

`decideMemberAccess` (`service/access_service.go:323-366`) checks `lifecycle_state`,
`enabled`, and the grant's own `expires_at_ms`, but never `member_access.expires_at_ms`
or `inactivity_limit_days`. Those move a member to `inactive` only when the expiry
worker runs (`expiry_worker.go`, interval `PORTUNUS_EXPIRY_WORKER_INTERVAL_MINUTES`,
default 60). Probe P1: a member one hour past hard expiry was granted.

Impact: a contractor or guest whose access ends at 17:00 can open doors until the
next sweep, up to an hour later by default (longer if the sweep fails or the worker
is configured slower). The audit row will say `credential_allowed`.

Recommendation: deny in `decideMemberAccess` when `ExpiresAt <= now` or the
inactivity window has lapsed (same arithmetic as `InactivateByInactivity`), with
reasons `member_expired` / `member_inactive`. Keep the worker for state bookkeeping
and audit. Add a test mirroring P1.

#### DB-BL-02 (medium): Re-archiving destroys restorable grants

`ArchiveMember` (`member_access_store.go:213`) updates any member regardless of state
and overwrites `archived_at_ms`. `RestoreMember` gives back only grants whose
`revoked_at_ms` equals the current `archived_at_ms` (`member_access_store.go:478-483`).
Archiving twice moves the marker past the grants the first archive revoked. Probe P2:
restore returned no doors and left the member `created`. The service (`member_access_service.go:267`)
adds no state guard, and the docs describe "Any state to archived" as allowed.

Recommendation: reject archive of an already-archived member (`ErrMemberAlreadyArchived`)
in the store transaction, or keep `archived_at_ms` when already archived.

#### DB-BL-03 (medium): Last-admin guard is check-then-act

`AdminUserService.SetEnabled`, `AssignRole`, and `SetExpiry`
(`admin_user_service.go:164,222,252`) call `CountEnabledAdminsWithRole` through the
pool, then perform the write in a separate worker transaction. Two concurrent
requests disabling (or demoting) the last two admins can both see `n=2` and both
succeed, leaving no enabled admin. The window is small on a single-operator site but
real on a shared console.

Recommendation: move the count into the same `writer.Do` transaction as the update
(a store method such as `SetAdminUserEnabledGuarded`), or add a trigger that aborts an
update leaving zero enabled, unexpired `admin` holders.

#### DB-INT-01 (medium): Lifecycle rules live only in Go

The `lifecycle_state` CHECK lists values, not transitions. Nothing in the database
stops `archived` to `active`, `created` to `active` without a grant, or `inactive`
with a null `inactive_reason` (P5). `state_changed_at_ms` defaults to `0`, which the
inactivity sweep treats as 1970 (`member_access_store.go:304`), so a row written
without it is immediately eligible. `enabled` is a second, independent deny switch
next to `lifecycle_state`; a disabled member stays `active` and its inactivity clock
still runs.

Recommendation: add a CHECK pairing `inactive_reason` with `inactive`, and a
`BEFORE UPDATE OF lifecycle_state` trigger that whitelists the transitions listed in
[business_rules.md](business_rules.md) (MBR rules). Decide whether `enabled` should
remain separate from lifecycle (see open question Q4).

#### DB-INT-02 (medium): Credential binding rules are incomplete

- **Silent replacement.** `AttachCredential` overwrites an existing card hash
  (`member_access_store.go:170`). Probe P3: no error, the old card stops working, and
  the audit entry has `details=nil`, so the log cannot show that a card was swapped.
- **Attach to archived/inactive members** is allowed (P4) while grants to them are refused.
- **Archived cards are locked forever.** Archiving keeps `credential_hash`, the column
  is `UNIQUE`, and `checkCredentialUniqueness` (`member_access_service.go:160`)
  rejects any reuse with `ErrDuplicateCredentialInactive`. There is no path to clear
  a card from an archived member, so a returned or reissued card can never be enrolled
  to another person.

Recommendation: decide the rules (Q1 to Q3), then enforce them in the store
transaction. At minimum, audit replacement with a marker (`replaced_previous: true`,
never the hash).

#### DB-INT-03 (low): No delete guard on members, accounts and grants

Modules, doors and roles have `BEFORE DELETE` triggers. `member_access`,
`admin_users`, and `door_authorizations` do not, and FK actions would cascade:
deleting a member removes all its grants (`ON DELETE CASCADE`) and nulls
`access_events.member_uuid` and `admin_users.member_uuid` (`ON DELETE SET NULL`),
erasing who was let in. Probe P5 confirmed. No Go path issues these deletes today;
the gap matters for future code and for anyone with SQL access.

Recommendation: add `*_no_delete` triggers on `member_access`, `admin_users`,
`door_authorizations` to match the no-deletes policy.

#### DB-INT-04 (low): Pre-transaction checks (TOCTOU)

Several guards read state through the pool and then write in a separate transaction:
door-retired check before `CommissionModule` (`admin_service.go:200`), member-state and
door-retired checks before `GrantAuthorization` (`door_authorization_service.go:90-120`),
and role existence before `AssignRole`. A concurrent retire or archive can slip
between. Every resulting state fails closed at decision time (retired door or archived
member is denied), so this is integrity drift, not an open door.

Recommendation: repeat the guard inside the store transaction, as `ReplaceModule`
and `RetireDoor` already do.

#### DB-INT-05 (low): RBAC data has no DB guard

`role_permissions.permission` is free text; P5 inserted `root.everything`. The
`admin` role's immutability is a Go check. `SetRolePermissions`
(`role_store.go:181`) deletes all rows and reinserts, so `granted_at_ms` no longer
says when each permission was first granted (the audit entry does keep added/removed).

Recommendation: a `permissions` catalog table with FK, or a CHECK generated from
`internal/portunus/permissions`; a trigger blocking changes to `role_id='admin'` rows;
diff-based updates that keep existing rows.

#### DB-INT-06 (info): Dead columns

`member_access.status` and `provisioning_status` are frozen by trigger and unread.
`promoted_from_uuid` is selected but has no writer. Harmless; note for a future
table rebuild.

---

## 3. Record keeping and lifecycle

### 3.1 What is kept, changed, or removed

| Table | Insert | Update | Delete | Traceability columns |
|-------|--------|--------|--------|----------------------|
| `access_events` | per decision | never (code) | never (code) | module, door (resolved at write), member, card hash, reason, `received_at_ms`, device `requested_at_ms` |
| `audit_log` | per admin/system action | never (code) | never (code) | `actor_uuid`, `actor_type`, `ip_address`, `result`, free-form `details`, UUIDv7 id |
| `module_heartbeats` | per heartbeat | never | pruned > 30 d (`heartbeat_store.go:121`) | n/a (telemetry) |
| `sessions` | login | never | logout, password change, sweep (`session_store.go:62-83`) | none; login/logout are in `audit_log` |
| `role_permissions` | role edit | never | replaced wholesale on edit (`role_store.go:186`) | `granted_at_ms` (reset each edit) |
| `member_access` | create, sponsor | state, label, card, policy | never (code) | created/archived/restored by + at, sponsor, enrolling module |
| `door_authorizations` | grant, restore | revoke | never (code) | granted/revoked by + at, reason |
| `modules`, `doors`, `roles` | yes | yes, guarded | blocked by trigger | commissioned/revoked/retired/archived at (+ by for doors, roles) |
| `admin_users` | create | password, role, enabled, expiry, link | never (code) | `updated_at_ms` only; history is in `audit_log` |

### Findings

#### DB-REC-01 (medium): Evidence tables are mutable

`audit_log` and `access_events` have no update or delete triggers and no integrity
chain. Probe P5 rewrote every audit row's `result` and deleted both tables without
error. Anyone with write access to the file (the `portunus` service user, root, a
compromised server process) can alter history undetectably. For an access-control
system, these two tables are the evidence of who entered and who changed permissions.

Recommendation: `BEFORE UPDATE` and `BEFORE DELETE` triggers raising ABORT on both
tables (the planned archive job would then need a narrowly scoped exception, such as
moving rows by `INSERT INTO archive...` and a guarded delete keyed on a session flag
table). For tamper evidence, add a per-row hash chain
(`prev_hash`, `row_hash = SHA-256(prev_hash || canonical row)`) verified by an offline
tool. Triggers stop accidents and bugs; the chain detects deliberate edits.

#### DB-REC-02 (low): Evidence grows without bound

There is no retention or archival code for `access_events` or `audit_log`. The nightly
archive job in `docs/log_archive_plan.md` is a plan only; no Go code implements it on
`main`. At, say, 2,000 taps a day the access log adds roughly 730k rows a year; SQLite
handles this, but unpaged admin views and backups grow with it.

Recommendation: implement the archive plan, or record an explicit "keep forever"
decision (Q8).

#### DB-REC-03 (low): Audit details have no contract

`details` is free text (usually JSON). Some actions record before and after
(`module.update_details` keeps `previous_*`, role permission edits keep
`added`/`removed`); others record nothing (`member.credential_attach`,
`member.enable`/`disable`). Older entries hold plain text (handled with `json_valid`
in `audit_store.go:131`).

Recommendation: define a per-action schema with `before`/`after` for every mutation,
add `CHECK (details IS NULL OR json_valid(details))`, and test that every action
constant writes its fields.

---

## 4. Security and hardening

### Findings

#### DB-SEC-01 (medium): Session tokens stored in plaintext

`generateSessionID` (`auth_service.go:337`) makes a 256-bit random token, and
`CreateSession` stores it verbatim as `sessions.session_id`, the same value as the
`portunus_session` cookie. Read access to the DB file, its WAL, or any backup yields
live bearer tokens valid for up to 8 hours (`sessionDuration`). Card hashes are
keyed HMAC and passwords are bcrypt, so session IDs are the one directly replayable
secret in the database.

Recommendation: store `SHA-256(token)` as the key and look up by hashing the cookie.
No schema change beyond what the column holds; existing sessions would be invalidated
once at upgrade.

#### DB-SEC-02 (medium): Unknown module IDs create permanent rows

Both `HeartbeatService.Record` and `AccessService.Decide` call `NoteSeen` before
deciding anything, and `MarkSeen` inserts any module ID not already present
(`device_store.go:78`, `ensure_module.go:16`). Heartbeats from unknown modules are also
stored. The schema has no length or format check on `module_id`, and modules can never
be deleted. Probe P6: a 100,000-character ID was stored and could not be removed.

Who can reach this depends on the transport (HMAC enforcement and its shared secret
are gRPC/server audit scope). With HMAC off (local profile) anyone on the LAN can; with
HMAC on, any holder of the shared module secret can.

Recommendation: validate IDs against the chip-ID pattern (or a strict max length) at
the service boundary before `NoteSeen`; add `CHECK (length(module_id) <= 64)`; consider
recording unknown modules in a separate, prunable `module_sightings` table instead of
`modules`.

#### DB-SEC-03 (low): secure_delete off

In-process `PRAGMA secure_delete` is `0` (the system `sqlite3` CLI shows `1`, which is
misleading). Deleted session tokens and pruned heartbeats remain in free pages and WAL
frames until overwritten.

Recommendation: add `_pragma=secure_delete(1)` to the DSN in `db/open.go`; cost is
negligible at this write volume.

#### DB-SEC-04 (info): Controls confirmed working

- **No injection surface.** All values are bound parameters. The three dynamic
  queries (`access_event_store.go:192`, `audit_store.go:194`, `member_access_store.go:113`)
  build WHERE text only from constant fragments, and lists use `json_each(?)`.
- **Extensions disabled.** `load_extension` returns "not authorized".
  `trusted_schema=1` is the SQLite default; no application SQL functions are
  registered, so the exposure is limited to a tampered file.
- **File permissions.** DB directory created `0700`, DB file `0600`, and WAL/SHM
  chmodded `0600` at open (`db/open.go:28,70-72`); observed `-rw-------` on the scratch DB.
- **Card data.** Only `HMAC-SHA256(secret, raw UID)` is stored, 32 bytes enforced by
  CHECK. Without `PORTUNUS_CREDENTIAL_HASH_SECRET` the fallback is unkeyed SHA-256
  (`admin_service.go` `HashCredentialID`), which a 4 to 7 byte UID space makes
  brute-forceable; prod refuses to start without a secret (server audit to confirm).
- **Personal data.** `member_access.label` is bounded (1 to 100 chars) and may be
  cleared on archive; the audit log records that a label changed, not its text.
- **Bootstrap password file** `initial-admin-password.txt` is written `0600` next to
  the DB and never removed by the server (`auth_service.go:128`). After the forced first
  change it is stale, but it sits in the data directory and its backups. Server audit
  will cover the log fallback.

---

## 5. Operations and performance

### 5.1 Engine configuration as the server runs it

| Setting | Value | Source |
|---------|-------|--------|
| SQLite | 3.54.1 via `modernc.org/sqlite v1.63.0` (pure Go, no CGo) | probe |
| `journal_mode` | WAL (persistent) | DSN `db/open.go:39` |
| `synchronous` | NORMAL (1) | DSN |
| `foreign_keys` | ON (per connection) | DSN |
| `busy_timeout` | 5000 ms | DSN |
| `secure_delete` | 0 | default |
| `wal_autocheckpoint` | 1000 pages; `journal_size_limit` -1 (WAL never truncated) | default |
| `auto_vacuum` | NONE | default |
| Pool | `MaxOpenConns=1`, `MaxIdleConns=1`, no lifetime | `db/open.go:49-51` |
| Writes | All through `db.Worker`: one goroutine, queue of 256, one transaction per job | `db/worker.go` |
| Migrations | Embedded; each in its own transaction; refuses unknown applied versions | `db/migrate.go` |
| Statistics | No `sqlite_stat1` (ANALYZE never run) | `sqlite_master` |

### 5.2 Concurrency model

With one pooled connection, the worker's transaction and every pool read share the
same connection, so SQLite never sees concurrent access and "database is locked" is
impossible in-process. The cost is that **all** database work is serialized,
including reads. The scan of every `writer.Do` closure found no closure reading
through `s.db` (which would deadlock); keep that as a lint or review rule.
`Worker.Do` honors caller context while queued, and the worker drains its queue on
close (`worker.go:186-247`). The race suite passes.

### 5.3 Query plans on hot paths

| Query | Plan |
|-------|------|
| Member by card hash | `SEARCH member_access USING INDEX sqlite_autoindex_member_access_2` |
| Module + door binding | two PK searches |
| **Latest grant for (member, door)** (`door_authorization_store.go:88`, used by Decide) | **`SCAN door_authorizations` + temp B-tree for ORDER BY** |
| Grants by member / by door (`ListByMember`, `ListByDoor`) | `SCAN` + temp B-tree |
| `HasActiveAuthorization` | `SEARCH USING INDEX uidx_door_auth_active_grant` |
| Access log page by door | `SEARCH USING INDEX idx_access_events_door` |
| Audit by member subject | multi-index OR on `idx_audit_log_resource_time`, temp B-tree sort |
| Audit filtered by `result` only | `SCAN audit_log USING INDEX idx_audit_log_time` (walks newest first until LIMIT is met) |
| Expiry / prune / session sweeps | index range searches |

### Findings

#### DB-OPS-01 (medium): Door decision scans all grants

The three `door_authorizations` indexes are partial (`WHERE revoked_at_ms IS NULL`).
`GetAuthorization` omits that predicate (it needs revoked rows to report
`authorization_revoked`), so no index applies and every tap reads the whole table and
sorts. Grants accumulate forever (revocations are rows), so tap latency grows with
history.

Recommendation: add `CREATE INDEX idx_door_auth_member_door_time ON
door_authorizations(member_uuid, door_id, granted_at_ms DESC, authorization_id DESC)`;
it also serves `ListByMember`. Add `(door_id, granted_at_ms DESC)` for `ListByDoor`.

#### DB-OPS-02 (medium): Single connection couples door latency to console load

Because reads also hold the only connection, a slow read (unpaged `ListMembers`, an
audit search sorting with a temp B-tree, a large heartbeat prune) delays every door
decision behind it. WAL would allow concurrent readers, but the pool cap prevents it.

Recommendation: open a second `*sql.DB` for reads (`MaxOpenConns` 2 to 4,
`_pragma=query_only(1)`), keep the single writer connection for the worker. Measure on
the Pi with a seeded large log before and after.

#### DB-OPS-03 (low): Durability on power loss

WAL with `synchronous=NORMAL` never corrupts the database, but a power cut can roll
back the most recent committed transactions (those not yet checkpointed with fsync).
For this system those are access events and audit entries, the records most likely to
matter after an incident. The Pi deployment has no UPS assumption on record. Write
volume is low, so `FULL` costs little.

Recommendation: `synchronous=FULL` for the main DB, or document the accepted loss
window.

#### DB-OPS-04 (low): Applied migrations are not checksummed

`schema_migrations` records version and time only. Editing an already-applied
migration file changes new installs but not existing databases, with no warning, so
two deployments can claim the same version with different schemas.

Recommendation: store a SHA-256 of each migration's SQL and refuse to start on
mismatch (or a CI check that migration files are immutable once merged).

#### DB-OPS-05 (low): Backup story

The only backup guidance is manual (`docs/setup_server.md:173-184`): `cp` while
stopped or `sqlite3 .backup`. There is no schedule, retention, restore test, or
encryption, and backups contain live session tokens (DB-SEC-01) and the bootstrap
password file if the whole directory is copied.

Recommendation: a timer running `VACUUM INTO` (consistent and compact) to a `0600`
file, retention count, and a periodic `PRAGMA integrity_check` on the copy.

---

## Docs drift

Claims in `docs/database.md` checked against the code.

| Doc claim | Code reality |
|-----------|--------------|
| "Append-only audit log of access decisions" (line 397) and audit "kept forever" (line 65) | Append-only by convention only; the DB permits update and delete (DB-REC-01) |
| Restore gives back "the doors its most recent archiving revoked" (line 293) | True, but a second archive makes that set empty (DB-BL-02) |
| "Any state to archived" (line 291) | Includes archived to archived, which is the destructive case |
| Expiry moves members to inactive via the worker (line 288) | Correct, but the doc does not state that access is still granted between expiry and the sweep (DB-BL-01) |
| "for members, grants and accounts no code path issues a DELETE" (line 67) | True; the DB does not prevent it (DB-INT-03) |
| `synchronous=NORMAL` listed as a setting (line 22) | Correct; the data-loss trade-off is not stated (DB-OPS-03) |
| Log archiving (line 65, `log_archive_plan.md`) | Not implemented on `main` (DB-REC-02) |
| "The last non-expired admin account is protected from expiry" (line 340) | Protected, but not atomically (DB-BL-03) |

No claim was found to be outright false; the drift is in what the docs leave unsaid.

## Not done in this pass

- **Deployed schema check (plan step 8).** Comparing the epiphany mock-prod database's
  schema with this dump needs a read-only ssh session; awaiting your go-ahead.
- **Log archive DB dump.** No archiver exists, so there was no archive file to inspect.
- **Load test on the Pi** for DB-OPS-01/02; recommended once fixes are chosen.
