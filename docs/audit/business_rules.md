# Portunus business rules (derived from code)

Status: from [Audit 01: Database](01_database.md) (2026-12-02) and
[Audit 02: Server](02_server.md), [Audit 03: Firmware](03_firmware.md) and
[Audit 04: gRPC](04_grpc.md) (2026-12-03).

Rule text and evidence predate the credential model reset (PR #159): "member" now reads
"credential", and file references may have moved. The owner answered the open questions on
2026-12-04; the decisions, the phase that carries out each one and the state of every audit finding
are in the [remediation plan](remediation_plan.md).

Each rule states what the system does today, read from code and verified where noted.
It is not a statement of what it should do until its status says `confirmed`.

**Enforced by:** `DB` (constraint or trigger), `store` (inside the write transaction),
`service` (Go, outside the write transaction unless noted), `sweep` (background worker),
`route` (HTTP guard), `transport` (HMAC middleware or gRPC interceptor), `config`
(startup validation), `firmware` (access module), `none`.
**Status:** `observed` (read from code), `verified` (exercised by a probe or test in the
audit), `needs decision` (behavior exists but may not be intended, see open questions),
`confirmed` (you agreed it is the rule), `decided` (answered; the change is scheduled in the
remediation plan), `obsolete` (no longer applies after the credential model reset).

## Modules

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| MOD-01 | A module that contacts the server is recorded as discovered (disabled, uncommissioned) | store | `ensure_module.go:16` | verified (P6); phase 4: only chip-form IDs are recorded |
| MOD-02 | Only IDs of the form `ac-` or `pm-` plus 12 lowercase hex digits can be commissioned | service | `admin_service.go:72,170` | observed |
| MOD-03 | A module's type is fixed by its ID prefix: `ac-` access control unit, `pm-` provisioning enrollment unit | service | `admin_service.go:82` | observed |
| MOD-04 | An access control unit must be commissioned onto an existing, non-retired door | service (pre-tx) | `admin_service.go:196-209` | observed |
| MOD-05 | A provisioning unit has no door and must have a location | service | `admin_service.go:189-195` | observed |
| MOD-06 | A commissioned module keeps its door and type for life | DB | `trg_modules_binding_fixed` | observed |
| MOD-07 | Revoking a module is permanent; a revoked module cannot be re-enabled or recommissioned | DB + store | `trg_modules_revoke_permanent`, `module_admin_store.go:58` | observed |
| MOD-08 | Modules are never deleted and their IDs never reused | DB | `trg_modules_no_delete` | verified (P6) |
| MOD-09 | Replacement commissions a discovered module of the same type onto the old one's door/location and revokes the old one, atomically | store + service | `module_admin_store.go:81`, `admin_service.go:371` | observed |
| MOD-10 | A module is "known" only if enabled, commissioned and not revoked | store | `device_store.go:48` | observed |
| MOD-11 | Unknown module IDs are stored without format or length limits | none | P6 | [decided](remediation_plan.md#decisions) (Q5, phase 4) |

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
| MBR-09 | An account can archive a member in any state, including already archived; archiving revokes active grants (`member_archived`) and may clear the label | store | `member_access_store.go:213` | [decided](remediation_plan.md#decisions) (Q6, phase 2) |
| MBR-10 | Restore re-grants the doors revoked by the most recent archiving, skipping retired doors, expired grants and doors already held; with none given back the member returns to `created`, else `pending` | store | `member_access_store.go:450` | verified (P2) |
| MBR-11 | Reactivate moves `inactive` to `pending`, optionally with a new expiry | store | `member_access_store.go:382` | observed |
| MBR-12 | Inactive and archived members cannot receive door grants | service (pre-tx) | `door_authorization_service.go:113` | observed |
| MBR-13 | `enabled` is a separate on/off switch independent of lifecycle state | store | `member_access_store.go:139` | [decided](remediation_plan.md#decisions) (Q4, phase 2) |
| MBR-14 | Members are never deleted | none (no code path) | P5 | observed |

## Credentials

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| CRED-01 | A card is stored only as `HMAC-SHA256(secret, raw UID bytes)`, 32 bytes | service + DB CHECK | `admin_service.go` `HashCredentialID`; CHECK | observed |
| CRED-02 | A member holds at most one card; a card belongs to at most one member | DB UNIQUE | `member_access.credential_hash` | observed |
| CRED-03 | Attaching a card to a member that already has one replaces it silently | store | P3 | obsolete (Q1) |
| CRED-04 | A card can be attached to an inactive or archived member | none | P4 | obsolete (Q2) |
| CRED-05 | A card held by an archived member can never be enrolled to anyone else | DB UNIQUE + service | `member_access_service.go:160` | [decided](remediation_plan.md#decisions) (Q3, phase 2) |
| CRED-06 | An active member can sponsor a new card at a PEU, creating a `created` member | store | `member_access_store.go:50` | observed; see PEU-01..05 |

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
| DEC-08 | Member hard expiry and inactivity are **not** checked at decision time | none | P1, DB-BL-01 | [decided](remediation_plan.md#decisions) (Q7, phase 1) |
| DEC-09 | Every decision is written to `access_events`; a failed write never blocks the decision (availability first) and is counted for `/admin/v1/health` | service | `access_service.go:253` | observed |
| DEC-10 | A granted scan updates `last_access_at_ms` after the decision; failures are logged only | service | `access_service.go:69` | observed |
| DEC-11 | With HMAC on, the server signs every access decision over `access_resp\|{module_id}\|{credential_id}\|{nonce_hex}\|{1 or 0}`, on both transports | transport | `devicesig`, `server.go:398`, `grpcapi/server.go` | observed |

## Provisioning at a PEU (sponsor flow)

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| PEU-01 | Only a known PEU (`pm-`) module may provision; an ACU gets `unauthorized` and a denied access event | service | `provision_service.go:81-95` | observed |
| PEU-02 | Every request names a sponsor card, different from the member card, held by an `active` and enabled member; anything else is refused | service | `provision_service.go:137-155` | observed |
| PEU-03 | An unknown member card creates a new `created` member recording the sponsor and the PEU | store | `provision_service.go:167` | observed |
| PEU-04 | A member card of a member `inactive` by inactivity (not by hard expiry, expiry not passed, enabled) is reactivated to `pending` with its doors, by any active sponsor | store | `provision_service.go:185-203` | [decided](remediation_plan.md#decisions) (Q11, phase 2) |
| PEU-05 | Any other known card is refused with a duplicate status; every outcome is audited with the sponsor as a `member` actor | service | `provision_service.go:207,248` | observed |
| PEU-06 | The sponsor's own hard expiry is not checked (same gap as DEC-08) | none | `provision_service.go:153` | [decided](remediation_plan.md#decisions) (Q7, phase 1) |
| PEU-07 | At the PEU, the sponsor scans, the member scans, the sponsor scans again to confirm; any other card at confirm cancels; each step times out after 30 s and forgets the cards. Sponsor presence is proven only by the card UID | firmware | `provisioning_fsm.hpp`, `provisioning_fsm.cpp:477-517` | confirmed (Q16) |

## Door behavior at the module

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| DOOR-05 | Every unlock needs a live server grant; with the server or network down every card is denied after the decision timeout (fail-secure, no offline list) | firmware | `server_comm.cpp:924-944`, `system_fsm.cpp:577` | observed |
| DOOR-06 | A grant energizes the strike for `UNLOCK_HOLD_MS` (default 5 s); the door closing after opening re-locks at once; a failed lock is retried every 100 ms and reported as a strike fault | firmware | `system_fsm.cpp:633-784` | observed (component tests) |
| DOOR-07 | A grant is acted on only while a card read is pending; after the 16 s decision timeout the user is shown a deny | firmware | `system_fsm.cpp:549-591` | verified on hardware: a late grant opened the strike for the next, unauthorized card (B2, GRPC-LOG-01); with nothing pending it is ignored (B3) |
| DOOR-08 | The module acts on a grant only if the server's signature over its own nonce verifies (prod) | firmware | `server_comm.cpp:700-710` | observed (component tests) |
| DOOR-09 | A door opened without a grant, or held open, is not detected or reported | none | FW-LOG-02 | [decided](remediation_plan.md#decisions) (Q15, backlog) |
| DOOR-10 | A prod module with no NVS config halts; dev falls back to compile-time defaults with HMAC off | firmware | `main.cpp:174-196` | observed |
| DOOR-11 | A module's ID is fixed by its chip MAC and variant; NVS and Kconfig cannot set it | firmware | `portunus_nvs.cpp`, `module_id.cpp` | observed (unit tests against shared vectors) |

## Accounts, roles, sessions

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| ACCT-01 | Usernames unique; passwords bcrypt; new accounts must change password | DB + service | `admin_users` | observed |
| ACCT-02 | Accounts are disabled or expired, never deleted | none (no code path) | P5 | observed |
| ACCT-03 | At least one enabled, unexpired `admin` must remain | service (racy) | DB-BL-03 | fixed (phase 3: checked inside the write, only admins with no expiry count) |
| ACCT-04 | An account may not disable itself | service | `admin_user_service.go:155` | observed |
| ACCT-05 | An account can be linked to at most one member | DB partial unique index | `uidx_admin_users_member_uuid` | obsolete (account links removed) |
| RBAC-01 | Each account has one role; no role means no access | service | `auth_service.go` ResolveSession | observed |
| RBAC-02 | A caller can only assign roles, or set permissions, that are a subset of its own | service | `admin_user_service.go:210`, `role_service.go:296` | observed |
| RBAC-03 | The `admin` role's permissions cannot be changed | service | `role_service.go:290` | observed |
| RBAC-04 | Roles are archived, never deleted; system roles and roles held by an account cannot be archived; archived roles cannot be assigned | DB triggers + store | `trg_roles_*` | observed |
| SESS-01 | Sessions last 8 hours; each request re-checks account enabled, expiry and role | service | `auth_service.go:20,231` | observed |
| SESS-02 | Sessions are deleted on logout, password change/reset and by an hourly sweep | store | `session_store.go` | observed |
| SESS-03 | 5 failed sign-ins from one peer host in 60 s lock that host out (429) on both login routes, whatever usernames are tried; `X-Forwarded-For` is ignored | route | `login_limiter.go`, `auth.go:28` | fixed (phase 3: attempts count before the password check) |
| SESS-04 | The session cookie is `HttpOnly`, `SameSite=Strict`, `Path=/admin/`, and `Secure` when TLS is on | route | `session.go:88` | verified (L3) |
| SESS-05 | An account that must change its password can only change it, log out, and read `/admin/v1/health` | route | `session.go`, `server.go:116-118` | changed (phase 5: health needs `module.list` and a changed password) |
| SESS-06 | Disabling an account or changing its role takes effect on its next request, without ending sessions | service | `auth_service.go:230-285` | observed |
| ACCT-06 | Passwords are 12 to 72 bytes, bcrypt cost 12 | service | `auth_service.go:300-305` | observed |
| ACCT-07 | Account changes (role, enable, expiry, member link, password reset) are refused when the target's role holds a permission the caller lacks | service | `admin_user_service.go:310` | observed |
| ACCT-08 | An account cannot reset its own password (it uses change password) or set its own member link | service | `admin_user_reset.go:29`, `admin_user_service.go:282` | observed |
| ACCT-09 | A password reset gives a one-time temporary password, forces a change, and ends all the target's sessions | service | `admin_user_reset.go:127` | observed |
| ACCT-10 | On the server host, `portunus-server admin reset-password` resets any account without a session, optionally re-enabling it and clearing a passed expiry; audited as a `cli` actor | service | `admin_user_reset.go:69` | observed |
| ACCT-11 | First start with no accounts creates `admin` with a random password in a 0600 file beside the DB | service | `auth_service.go:100` | fixed (phase 3: audited as `admin_user.created` via first_run) |
| ACCT-12 | The last-admin rule (ACCT-03) is checked only for the present moment; future expiries can still leave no admin | service | `admin_user_service.go:250` | fixed (phase 3, SRV-RBAC-01) |
| RBAC-05 | Every admin route requires a session; all but logout, change password and health also require a permission and a changed password | route | `routes_test.go` matrix | verified (tests pass) |
| RBAC-06 | `_held` grant and revoke need a linked member that is active or pending, enabled, and holds an active grant on that door; `_any` needs nothing more | service | `door_authorization_service.go:212` | obsolete (held scope removed) |
| RBAC-07 | A held-scope grant's expiry is not limited by the grantor's own grant, and survives the grantor losing the door | none | `door_authorization_service.go:53-143` | obsolete (held scope removed; Q12 applies to sponsors) |
| RBAC-08 | `admin_user.edit` includes resetting another account's password | route | `ui_users.go:351` | fixed (phase 3: `admin_user.reset_password`) |

## Records

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| AUD-01 | Every admin and system change writes an `audit_log` entry with actor, type, action, resource, result, IP | service | `audit_store.go:26` | observed (server audit to check coverage) |
| AUD-02 | Audit entries and access events are never updated or deleted | none (no code path) | P5, DB-REC-01 | [decided](remediation_plan.md#decisions) (Q9, backlog) |
| AUD-03 | Audit entries and access events are kept indefinitely | none | DB-REC-02 | [decided](remediation_plan.md#decisions) (Q8, phase 6) |
| TEL-01 | Heartbeats are kept 30 days, pruned every 6 hours | sweep | `heartbeat_pruner.go`, config | observed |
| TEL-02 | A heartbeat from any module ID, known or not, is stored and marks the module seen | service | `heartbeat_service.go:47-66` | observed |
| AUD-04 | Console sign-ins (success, failure, lockout) are not audited; logout is | none | S7, SRV-AUTH-01 | fixed (phase 3) |
| AUD-05 | Admin audit entries are best-effort: written after the change commits, failures dropped silently | service | `audit.go:45`, SRV-ARCH-01 | fixed (phase 3: written in the change's transaction) |

## Device transport

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| DEV-01 | With `PORTUNUS_HMAC_SECRET` set, every device call must be signed with the fleet-wide secret: HTTP over the whole body, gRPC over a field projection | transport | `middleware.go:40`, `interceptors.go:83` | verified (L3) |
| DEV-02 | Access and provision calls must carry a nonce and an RFC 3339 `requested_at` within 60 s of server time; a nonce is single-use per module, shared across both transports | transport | `replay.go`, `main.go:159` | fixed (phase 4: nonce kept until requested_at + window) |
| DEV-03 | Heartbeats have no replay protection | none | S5, SRV-DEV-03 | observed |
| DEV-04 | A module's identity is the `module_id` it claims; there is no per-module key or certificate | none | SRV-DEV-01 | observed |
| DEV-05 | Device bodies are limited to 4 KiB on HTTP; gRPC uses the 4 MiB default, read before the signature is checked | transport | `proto.go:13` | fixed (phase 4: gRPC 4 KiB, unsigned calls refused before the read) |
| DEV-06 | Device traffic is TLS end to end; the module pins the CA and checks the hostname; a wrong CA fails closed and recovers | transport + firmware | `grpc_client.cpp:526-536` | verified on hardware (B4) and on the wire (W1) |
| DEV-07 | Only the projection fields are signed on gRPC: heartbeat health fields and `door_closed` are not | none | GRPC-INT-01 | fixed (phase 4: every field signed) |
| DEV-08 | No deadline crosses the link; the server decides and logs a grant even after the module gave up | none | GRPC-AUD-01 | partial (phase 4: grpc-timeout sent, gone callers not decided) |

## Configuration

| ID | Rule | Enforced by | Evidence | Status |
|----|------|-------------|----------|--------|
| CFG-01 | Profiles are `local` (default), `ci` and `prod`; anything else refuses to start | config | `config.go:29` | verified (L1) |
| CFG-02 | `prod` refuses to start without TLS cert and key, HMAC secret and credential-hash secret, or with allow-all | config | `config.go:98` | verified (L1, L3) |
| CFG-03 | Without a credential-hash secret the server refuses to start unless `PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH=true` | config | `main.go:98` | verified (L4) |
| CFG-04 | `ci` requires the gRPC listener and uses an ephemeral self-signed cert when none is given | config | `config.go:113`, `main.go:202` | verified (L4) |
| CFG-05 | Only `local` seeds dev data; gRPC reflection is on except in `prod` | config | `main.go:59,298` | verified (L3) |
| CFG-06 | Secret quality (length, the two secrets differing) is not checked | none | L2, SRV-CFG-02 | fixed (phase 5: prod needs 32+ characters and different secrets) |

## Open questions

Answered 2026-12-04 (answers below each question). See the [decisions](remediation_plan.md#decisions).

- **Q1 (CRED-03).** Should attaching a card to a member that already has one be
  refused (require explicit "replace card"), or allowed but audited as a replacement?
  - Cards are never assigned to a member, this is not possible. Cards (aka credentials) are what is tracked in Portunus. It is not possible to assign multiple credentials to a single "member" / user, as these concepts only exist in the Admin UI console.
- **Q2 (CRED-04).** Should cards be attachable to inactive or archived members?
  - No. See previous response.
- **Q3 (CRED-05).** When a member is archived, should its card be released (hash
  cleared, recorded in audit) so the physical card can be reissued?
  - Members are not archived, only credentials are. Regarding the Admin UI console, and with the exception of the currently three system roles and Admin account, any credential, module, door, or member can be archived as long as it is recorded in an audit record.
- **Q4 (MBR-13).** Is `enabled` still needed alongside `lifecycle_state`, or should
  "disabled" become a lifecycle state (with its own clock behavior)?
  - `archived` should be the `lifecycle_state`. Anything `archived` is essentials blocked from ever gaining access until it is un-`archived`.
- **Q5 (MOD-11).** Should the server record sightings of IDs that are not chip-form
  at all, and if so, in `modules` or a separate prunable table?
  - Right now, no. In the future, IDs could be from any form (mobile phone NFC, SF Muni Clipper Card, etc.) This will make the scanning much more complex, but it is not being handled right now.
- **Q6 (MBR-09).** Should archiving an already-archived member be refused?
  - Yes. It should be clarified, duplicate records where one shows an entity `archived`, and the other shows it not `archived` should never occur. However, if they do, Portunus should throw an error, (scream loudy that something is not right), then default to `archived`. 
- **Q7 (DEC-08).** Should a member's hard expiry and inactivity limit deny at the
  moment they pass, rather than at the next sweep? (Recommended: yes.)
  - I need more clarity on this question. I don't know if you mean, when a credential is scanned and validation shows that a hard expiry or inactivity limit has passed set a flag, vs continually scan for hard expiries and update flags when found. Both should be implemented. When credential scans occur, all validation should be accomplished and any missing updates should be made. There should also be a worker that is running to evaluate flags and mark items to be confirmed or updated. Care should be take to ensure no race issues arise.
    Confirm if this is what you are asking.
- **Q8 (AUD-03).** Keep access events and audit entries forever, or build the archive
  job from `log_archive_plan.md`? What retention period?
  - Yes, forever. However, these should be extracted and placed in long-term storage eventually. A time period defined by the Admin would be appropriate, but 90 days sounds like a nice default.
- **Q9 (AUD-02).** Should the database itself forbid changes to evidence tables, and
  do you want tamper evidence (hash chain)?
  - It would be nice to implemented these, but not needed. Add as a low priority feature update.
- **Q10 (AUD-04, ACCT-11).** Should sign-ins, failed sign-ins, lockouts and the
  first-run admin creation be audited? (Recommended: yes.)
  - Yes. Anything about permissions, access grants/denies, and login-outs should be auditable. Along with reconfigurations of the system.
- **Q11 (PEU-04).** Should any active member be able to bring back any member that
  lapsed from inactivity, with its doors, at a PEU? Or only a sponsor who holds those
  doors, or the member's original sponsor?
  - Only an Admin console member with appropriate permissions. (not necessarily mirrored). There is no relationship from an Admin console member's account to a credential, so there would be no way to know if they have the access assigned to them or not. The PEU is low authority than an Admin console member.
- **Q12 (RBAC-07).** Should a held-scope grant end no later than the grantor's own
  grant on that door? Should `revoke_held` reach grants made by `_any` accounts?
  - Yes, any hard expiries should be mirrored to the sponsored credential along with any schedules or timeouts. If they need to be edited, it should go to an Admin console member.
- **Q13 (RBAC-08).** Should password reset be its own permission, and may one `admin`
  reset another `admin`, or only the host CLI?
  - Yes. Admin can reset another Admin.
- **Q14 (AUD-05).** Should an admin change fail when its audit entry cannot be
  written (fail closed for admin actions, availability first for doors)?
  - Yes, but only if multiple attempts are made. Should an audit entry fail to be recorded, it would break trust with the user. It would also be an indicator that a larger issue is potentially happening with the server/database.
- **Q15 (DOOR-09).** Should a door opened without a grant (forced) or left open past
  a limit raise an alarm event? What limit?
  - Yes. Not implemented now, but it would send emails to appropriate addres, or take on some other action TBD.
- **Q16 (PEU-07).** Is a sponsor's card UID enough proof of the sponsor's presence, or
  should sponsoring need something a cloned UID cannot supply (a PIN, a console
  approval, or a sponsor-capable card type)?
  - For now, a sponsor's card UID is proof enough. Before granting access permissions, the sponsor should be required to scan again and compare the last scan to the previous one to ensure they acknowledge they permissions they are granting.
