# Portunus business rules (derived from code)

Status: first cut from [Audit 01: Database](01_database.md), 2026-12-02. Later audits
(server, firmware, gRPC) add and refine rows.

Each rule states what the system does today, read from code and verified where noted.
It is not a statement of what it should do until its status says `confirmed`.

**Enforced by:** `DB` (constraint or trigger), `store` (inside the write transaction),
`service` (Go, outside the write transaction unless noted), `sweep` (background worker),
`none`.
**Status:** `observed` (read from code), `verified` (exercised by a probe or test in the
audit), `needs decision` (behavior exists but may not be intended, see open questions),
`confirmed` (you agreed it is the rule).

## Modules

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| MOD-01 | A module that contacts the server is recorded as discovered (disabled, uncommissioned) | store | `ensure_module.go:16` | verified (P6) |
| MOD-02 | Only IDs of the form `ac-` or `pm-` plus 12 lowercase hex digits can be commissioned | service | `admin_service.go:72,170` | observed |
| MOD-03 | A module's type is fixed by its ID prefix: `ac-` access control unit, `pm-` provisioning enrollment unit | service | `admin_service.go:82` | observed |
| MOD-04 | An access control unit must be commissioned onto an existing, non-retired door | service (pre-tx) | `admin_service.go:196-209` | observed |
| MOD-05 | A provisioning unit has no door and must have a location | service | `admin_service.go:189-195` | observed |
| MOD-06 | A commissioned module keeps its door and type for life | DB | `trg_modules_binding_fixed` | observed |
| MOD-07 | Revoking a module is permanent; a revoked module cannot be re-enabled or recommissioned | DB + store | `trg_modules_revoke_permanent`, `module_admin_store.go:58` | observed |
| MOD-08 | Modules are never deleted and their IDs never reused | DB | `trg_modules_no_delete` | verified (P6) |
| MOD-09 | Replacement commissions a discovered module of the same type onto the old one's door/location and revokes the old one, atomically | store + service | `module_admin_store.go:81`, `admin_service.go:371` | observed |
| MOD-10 | A module is "known" only if enabled, commissioned and not revoked | store | `device_store.go:48` | observed |
| MOD-11 | Unknown module IDs are stored without format or length limits | none | P6 | needs decision (Q5) |

## Doors

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| DOOR-01 | A door needs an ID and a name; IDs are never reused | service + PK | `admin_service.go:424`, `module_admin_store.go:227` | observed |
| DOOR-02 | Doors are never deleted; retirement is permanent | DB | `trg_doors_no_delete`, `trg_doors_retire_permanent` | observed |
| DOOR-03 | A door with an active (commissioned, unrevoked) module cannot be retired | store | `module_admin_store.go:293` | observed |
| DOOR-04 | Retiring a door revokes its active grants (`door_retired`) and returns members left with no door to `created` | store | `module_admin_store.go:304-331` | observed |

## Members and lifecycle

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| MBR-01 | States: `created`, `pending_permission_assignment`, `active`, `inactive`, `archived` | DB (values only) | `lifecycle_state` CHECK | observed |
| MBR-02 | First door grant moves `created` to `pending` | store | `member_state.go:17` | observed |
| MBR-03 | Revoking a member's last active grant moves `pending` back to `created` | store | `member_state.go:33` | observed |
| MBR-04 | `pending` becomes `active` on the first granted scan, or by `member.activate` when it holds an active, unexpired grant | store | `member_access_store.go:179,415` | observed |
| MBR-05 | `active`/`pending` become `inactive` (`hard_expiry`) when `expires_at` passes, at the next sweep | sweep | `member_access_store.go:282` | verified (P1) |
| MBR-06 | `active`/`pending` become `inactive` (`inactivity`) when `max(last scan, state change) + limit days` passes, at the next sweep | sweep | `member_access_store.go:294` | observed |
| MBR-07 | `inactive` longer than `PORTUNUS_MEMBER_ARCHIVE_AFTER_DAYS` (7) is archived by the system, revoking grants | sweep | `member_access_store.go:310` | observed |
| MBR-08 | `created` longer than `PORTUNUS_PENDING_TTL_DAYS` (7) is archived by the system | sweep | `member_access_store.go:569` | observed |
| MBR-09 | An account can archive a member in any state, including already archived; archiving revokes active grants (`member_archived`) and may clear the label | store | `member_access_store.go:213` | needs decision (Q6, DB-BL-02) |
| MBR-10 | Restore re-grants the doors revoked by the most recent archiving, skipping retired doors, expired grants and doors already held; with none given back the member returns to `created`, else `pending` | store | `member_access_store.go:450` | verified (P2) |
| MBR-11 | Reactivate moves `inactive` to `pending`, optionally with a new expiry | store | `member_access_store.go:382` | observed |
| MBR-12 | Inactive and archived members cannot receive door grants | service (pre-tx) | `door_authorization_service.go:113` | observed |
| MBR-13 | `enabled` is a separate on/off switch independent of lifecycle state | store | `member_access_store.go:139` | needs decision (Q4) |
| MBR-14 | Members are never deleted | none (no code path) | P5 | observed |

## Credentials

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| CRED-01 | A card is stored only as `HMAC-SHA256(secret, raw UID bytes)`, 32 bytes | service + DB CHECK | `admin_service.go` `HashCredentialID`; CHECK | observed |
| CRED-02 | A member holds at most one card; a card belongs to at most one member | DB UNIQUE | `member_access.credential_hash` | observed |
| CRED-03 | Attaching a card to a member that already has one replaces it silently | store | P3 | needs decision (Q1) |
| CRED-04 | A card can be attached to an inactive or archived member | none | P4 | needs decision (Q2) |
| CRED-05 | A card held by an archived member can never be enrolled to anyone else | DB UNIQUE + service | `member_access_service.go:160` | needs decision (Q3) |
| CRED-06 | An active member can sponsor a new card at a PEU, creating a `created` member | store | `member_access_store.go:50` | observed (server audit to trace) |

## Door grants

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| GRANT-01 | Access is granted to doors, never modules | DB schema | `door_authorizations.door_id` | observed |
| GRANT-02 | At most one active grant per member and door | DB partial unique index + store | `uidx_door_auth_active_grant` | observed |
| GRANT-03 | Grants may carry their own expiry | store/service | `expires_at_ms` | observed |
| GRANT-04 | Grants are revoked, never deleted, with who, when and why (`account`, `member_archived`, `door_retired`) | store | `door_authorization_store.go:62` | observed |
| GRANT-05 | No grant to a retired door | service (pre-tx) | `door_authorization_service.go:90` | observed |

## Access decision

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| DEC-01 | Unknown, disabled, uncommissioned or revoked module: deny `unknown_module` | service | `access_service.go:157` | observed |
| DEC-02 | Module that is not an ACU, has no door, or whose door is retired: deny | service | `access_service.go:305` | observed |
| DEC-03 | Unparseable card ID: deny `invalid_credential_format` | service | `access_service.go:183` | observed |
| DEC-04 | No member with this card: deny `credential_not_found` | service | `access_service.go:331` | observed |
| DEC-05 | Member not `active` or `pending`: deny with the state's reason; unknown states deny | service | `access_service.go:340` | observed |
| DEC-06 | Disabled member: deny `member_disabled` | service | `access_service.go:347` | observed |
| DEC-07 | Latest grant for (member, door) missing, revoked or expired: deny | service | `access_service.go:351-363` | observed |
| DEC-08 | Member hard expiry and inactivity are **not** checked at decision time | none | P1, DB-BL-01 | needs decision (Q7) |
| DEC-09 | Every decision is written to `access_events`; a failed write never blocks the decision (availability first) and is counted for `/admin/v1/health` | service | `access_service.go:253` | observed |
| DEC-10 | A granted scan updates `last_access_at_ms` after the decision; failures are logged only | service | `access_service.go:69` | observed |

## Accounts, roles, sessions

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| ACCT-01 | Usernames unique; passwords bcrypt; new accounts must change password | DB + service | `admin_users` | observed |
| ACCT-02 | Accounts are disabled or expired, never deleted | none (no code path) | P5 | observed |
| ACCT-03 | At least one enabled, unexpired `admin` must remain | service (racy) | DB-BL-03 | observed |
| ACCT-04 | An account may not disable itself | service | `admin_user_service.go:155` | observed |
| ACCT-05 | An account can be linked to at most one member | DB partial unique index | `uidx_admin_users_member_uuid` | observed |
| RBAC-01 | Each account has one role; no role means no access | service | `auth_service.go` ResolveSession | observed |
| RBAC-02 | A caller can only assign roles, or set permissions, that are a subset of its own | service | `admin_user_service.go:210`, `role_service.go:296` | observed |
| RBAC-03 | The `admin` role's permissions cannot be changed | service | `role_service.go:290` | observed |
| RBAC-04 | Roles are archived, never deleted; system roles and roles held by an account cannot be archived; archived roles cannot be assigned | DB triggers + store | `trg_roles_*` | observed |
| SESS-01 | Sessions last 8 hours; each request re-checks account enabled, expiry and role | service | `auth_service.go:20,231` | observed |
| SESS-02 | Sessions are deleted on logout, password change/reset and by an hourly sweep | store | `session_store.go` | observed |

## Records

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| AUD-01 | Every admin and system change writes an `audit_log` entry with actor, type, action, resource, result, IP | service | `audit_store.go:26` | observed (server audit to check coverage) |
| AUD-02 | Audit entries and access events are never updated or deleted | none (no code path) | P5, DB-REC-01 | needs decision (Q9) |
| AUD-03 | Audit entries and access events are kept indefinitely | none | DB-REC-02 | needs decision (Q8) |
| TEL-01 | Heartbeats are kept 30 days, pruned every 6 hours | sweep | `heartbeat_pruner.go`, config | observed |

## Open questions

These need your call before the rules above can be marked `confirmed`.

- **Q1 (CRED-03).** Should attaching a card to a member that already has one be
  refused (require explicit "replace card"), or allowed but audited as a replacement?
- **Q2 (CRED-04).** Should cards be attachable to inactive or archived members?
- **Q3 (CRED-05).** When a member is archived, should its card be released (hash
  cleared, recorded in audit) so the physical card can be reissued?
- **Q4 (MBR-13).** Is `enabled` still needed alongside `lifecycle_state`, or should
  "disabled" become a lifecycle state (with its own clock behavior)?
- **Q5 (MOD-11).** Should the server record sightings of IDs that are not chip-form
  at all, and if so, in `modules` or a separate prunable table?
- **Q6 (MBR-09).** Should archiving an already-archived member be refused?
- **Q7 (DEC-08).** Should a member's hard expiry and inactivity limit deny at the
  moment they pass, rather than at the next sweep? (Recommended: yes.)
- **Q8 (AUD-03).** Keep access events and audit entries forever, or build the archive
  job from `log_archive_plan.md`? What retention period?
- **Q9 (AUD-02).** Should the database itself forbid changes to evidence tables, and
  do you want tamper evidence (hash chain)?
