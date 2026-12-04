# Portunus: Credential Model Plan

> **Status: implemented 2026-12-03** on branch `feat/credential-model`. See §7 for where the build differs from this plan. Replaces the "member" model described in [Member lifecycle and PEU sponsor plan](member_lifecycle_plan.md). Nothing here is built yet.

## 1. Why

Portunus provides secure access without storing data about people. It knows a credential (the keyed hash of a card UID) and which doors that credential opens. A separate system, outside Portunus, maps a credential to a person.

The schema and code drifted away from that. The credential record is called a "member", carries a free-text `label` that invites names, can exist without a credential hash, and can be linked to an admin console account. Access rules are per door but have no time limits.

This plan starts the database again from one baseline schema built around credentials, adds a schedule to every door grant, and renames "member" to "credential" through the server, the admin console, the proto comments and the docs. The system is not in production, so there is no migration path from the old schema.

## 2. Decisions

| # | Decision |
|---|---|
| C1 | **Portunus stores no data about people.** The only people it knows are admin console accounts (username, password, role). Everything a door decision uses is about a credential. |
| C2 | **An account needs no credential, and a credential is never linked to an account.** `admin_users.member_uuid` goes away. |
| C3 | **The external key is an opaque credential ID** (`credential_id`, a random UUID). The external system joins on it. The credential hash and the raw UID never leave the server. |
| C4 | **A credential always has a hash.** A credential row exists only once a card has been read (at a PEU) or entered (by an account). |
| C5 | **No free text that can name a person** is stored on a credential. `label` is dropped. |
| C6 | **Access is granted to a door, never to a module,** through a door grant: one credential, one door, its own schedule and expiry. At most one active grant per credential and door. |
| C7 | **Each grant has a schedule** (§4.3): a flag saying whether it applies, and for each day of the week an on/off flag with its own start time and duration in minutes (at most 1440). The schedule not applying means 24/7. A schedule that applies with no day on means no access, and a day that is on without a start or duration opens nothing. |
| C8 | **The lifecycle is a credential lifecycle**, with the five states already in use (`created`, `pending_permission_assignment`, `active`, `inactive`, `archived`). Only the subject changes. |
| C9 | **The PEU sponsor flow stays.** Where PEUs are placed, and so who can sponsor, is the system owner's decision. |
| C10 | **A sponsor can only hand out doors it already holds** (§4.6), with a schedule and expiry no wider than its own grant. Only an account can grant beyond that. |
| C11 | **ISO standards by default** unless a decision here says otherwise: ISO 8601 timestamps (RFC 3339) and `HH:MM` times in the API and UI, IANA time zone names, and the ISO week order Monday to Sunday. Where a day needs a number, Monday = 0 (an explicit exception: ISO 8601 numbers them 1 to 7). |
| C12 | **Records are kept.** No credential, grant, door or module is deleted. Removal means archiving or revoking, as today. |

## 3. Ground rules

- One branch, `feat/credential-model`, with one commit per layer. Every commit builds and passes `task test:server`, and the branch passes `task ci:all` before the PR.
- Read the skills first: `access-control-change` (decision and expiry worker), `credential-hashing` (enrollment and lookup), `proto-contract-change` (proto rename), `sqlite-migration` (baseline).
- **The access decision never fails open.** Every schedule outcome is an explicit grant or deny step, tested with `PORTUNUS_ALLOW_ALL` off and a real hash secret. `TestAccess_FirmwareEnrolledCredential_IsGranted` keeps its firmware-side inputs and is renamed only.
- **Proto stays append-only.** Renaming a field keeps its number and type, so the wire format does not change.

## 4. Design

### 4.1 Tables

The baseline replaces migrations 0001 to 0040 with one `0001_baseline.sql` (schema plus role and permission seeds).

**`credentials`** (replaces `member_access`)

| Column | Notes |
|---|---|
| `credential_id TEXT PRIMARY KEY` | Random UUID, the external key (C3) |
| `credential_hash BLOB NOT NULL UNIQUE` | 32 bytes, `HashCredentialID(rawUID, secret)` only |
| `lifecycle_state TEXT NOT NULL` | The five states (C8), checked |
| `inactive_reason TEXT` | `hard_expiry` or `inactivity`, set only while `inactive` |
| `state_changed_at_ms INTEGER NOT NULL` | When the current state began |
| `enabled INTEGER NOT NULL DEFAULT 1` | An account's hold, independent of state |
| `expires_at_ms INTEGER` | Hard expiry for the credential |
| `inactivity_limit_days INTEGER` | Per credential; no default |
| `last_access_at_ms INTEGER` | Last granted scan |
| `created_at_ms INTEGER NOT NULL` | |
| `created_by_account TEXT` | Set when an account entered it |
| `sponsored_by_credential_id TEXT` | Set when a sponsor enrolled it |
| `enrolled_at_module_id TEXT` | The PEU, when sponsored |
| `archived_at_ms`, `archived_by`, `restored_at_ms`, `restored_by` | As today |

Dropped from `member_access`: `label`, `status`, `provisioning_status`, `promoted_from_uuid`, `activated_at_ms` (superseded by `state_changed_at_ms`).

**`door_grants`** (replaces `door_authorizations`)

| Column | Notes |
|---|---|
| `grant_id INTEGER PRIMARY KEY AUTOINCREMENT` | |
| `credential_id TEXT NOT NULL REFERENCES credentials` | No cascade: credentials are never deleted |
| `door_id TEXT NOT NULL REFERENCES doors` | |
| `granted_at_ms INTEGER NOT NULL` | |
| `granted_by_account TEXT` / `granted_by_credential_id TEXT` | Exactly one is set: an account or a sponsor |
| `expires_at_ms INTEGER` | |
| `schedule_applies INTEGER NOT NULL DEFAULT 0` | 0 = 24/7 (C7) |
| `mon`, `tue`, `wed`, `thu`, `fri`, `sat`, `sun` `INTEGER NOT NULL DEFAULT 0` | One Boolean per day |
| `mon_start_minute` ... `sun_start_minute INTEGER` | That day's start, minutes after local midnight, 0 to 1439 |
| `mon_duration_minutes` ... `sun_duration_minutes INTEGER` | That day's duration, 1 to 1440 |

A day's start and duration are kept when the day is turned off, so turning it back on restores them; they are ignored while it is off.
| `revoked_at_ms`, `revoked_by`, `revoked_reason` | Reasons `account`, `credential_archived`, `door_retired` |

A unique partial index keeps one active grant per credential and door. Changing a grant's schedule updates the row and writes an audit entry with the old and new schedule, so history is kept without a second table.

**Other tables**

- `admin_users`: drop `member_uuid` (C2).
- `access_events`: `credential_id` replaces `member_uuid`. `credential_hash` stays so an unknown card's scans can be grouped before it is enrolled.
- `audit_log`: actor type `member` becomes `credential`.
- `doors`, `modules`, `module_heartbeats`, `roles`, `role_permissions`, `sessions`: unchanged, triggers included.

### 4.2 Lifecycle

States and transitions are those of the [member lifecycle plan](member_lifecycle_plan.md#41-states) with "member" read as "credential". Audit actions are renamed `credential.*` (`credential.sponsor_enroll`, `credential.reactivate`, ...). `the member archive setting is now `PORTUNUS_CREDENTIAL_ARCHIVE_AFTER_DAYS`.

One change: a sponsored enrollment can now come with doors (§4.6), so it can go straight to `pending_permission_assignment` instead of `created`.

### 4.3 Schedules

A grant's schedule is evaluated in the site time zone, set by `PORTUNUS_TIMEZONE` (an IANA name such as `America/Los_Angeles`). Prod refuses to start without it; `local` and `ci` default to UTC. The binary embeds the time zone database (`time/tzdata`), so the Pi needs no system tzdata.

- `schedule_applies = 0`: the schedule is ignored; the grant is 24/7.
- `schedule_applies = 1` and no day is on with both a start and a duration: no access (deny `schedule_empty`).
- Otherwise each day that is on, with a start and a duration, opens one window at its own start time that lasts its own duration. A day on without a start or a duration opens nothing. A window belongs to the day it **starts** on, so Monday 22:00 for 480 minutes covers Monday 22:00 to Tuesday 06:00, whether or not Tuesday is on. A duration of 1440 is the whole day. Windows from neighboring days may overlap; access is granted if any window covers the scan.
- The window is `[start, start + duration)`: open at the start minute, closed at the end minute.
- Duration counts elapsed minutes. On a daylight saving change, a window keeps its length, so its end shifts by an hour on the wall clock. A start time that does not exist that day (skipped by the change) opens at the next valid instant.

Outside every window: deny `outside_schedule`.

The API and UI show each day's start as `HH:MM` and its duration in minutes, and display the derived end time (with "+1 day" when it wraps). There is no stored end time.

### 4.4 The access decision

`decideCredentialAccess` keeps today's order and adds one step:

1. Credential lookup by hash: `credential_not_found`.
2. State: `created` → `credential_created`, `inactive` → `credential_inactive`, `archived` → `credential_archived`, unknown state → `denied`.
3. `!enabled` → `credential_disabled`.
4. Grant lookup for the module's door: `credential_not_authorized`, `authorization_revoked`, `authorization_expired`.
5. **Schedule** (§4.3): `schedule_empty`, `outside_schedule`.
6. Grant `credential_allowed`.

The schedule step runs only after every other check passes, so a deny for an unknown or disabled credential never reveals a schedule. New reason codes fit the 32-character Nanopb limit. `member_lookup_error` becomes `credential_lookup_error`.

### 4.5 Permissions

`member.*` becomes `credential.*` (`enroll`, `list`, `view`, `edit`, `disable`, `archive`, `reactivate`, `restore`, `activate`).

The `door_auth.*_held` and `*_any` pairs become one set, `door_grant.grant`, `door_grant.revoke` and `door_grant.list`. The `_held` scope relied on an account's linked member, which no longer exists (C2). Editing a schedule needs `door_grant.grant`. Seeds keep today's role split: admin gets everything, operator gets the day-to-day set, viewer gets the lists.

### 4.6 Sponsors and doors

A sponsor is an `active`, enabled credential scanning at a PEU (unchanged). New:

- **Enrollment copies the sponsor's doors.** The new credential gets a grant for each door where the sponsor holds an active, unexpired grant. Each copy has the sponsor's schedule and an expiry no later than the sponsor's grant expiry. `granted_by_credential_id` records the sponsor. With no doors to copy, the credential stays `created`, as today.
- **A sponsor can't widen access.** Only an account with `door_grant.grant` can give a door the sponsor doesn't hold, or a wider schedule or later expiry.
- **Reactivation** keeps the credential's own grants, as today. It does not copy the sponsor's.
- **A sponsored credential is managed independently.** When the sponsor later loses a door or is archived, grants it handed out stay; only an account changes them.

Every sponsor event, refusals included, is audited with the sponsor as the actor and the doors copied.

### 4.7 Proto and firmware

- `ProvisionCredentialResponse.member_uuid = 1` is renamed `credential_id = 1` (same number and type).
- Comments and reason strings say "credential" instead of "member". The firmware gets wording changes only, plus a check that nothing parses the old reason strings.
- HMAC projections are unchanged.

### 4.8 Admin console and REST

- "Members" pages become "Credentials", listed by `credential_id`, state, last access and door count. The page shows provenance (account or sponsor and PEU), never a name.
- The grant editor gets the schedule: an "applies" toggle, then one row per day, Monday to Sunday: an on/off checkbox, the start (`HH:MM`), the duration in minutes, and the derived end.
- REST: `/admin/v1/members/...` becomes `/admin/v1/credentials/...`; door grants move to `/admin/v1/door-grants`. Times are RFC 3339; a schedule is `{"applies": bool, "days": {"mon": {"on": bool, "start": "HH:MM", "duration_minutes": int}, ...}}`, keyed by ISO day order Monday to Sunday.
- Accounts pages lose the linked-member field.

## 5. Work order

1. This plan, approved.
2. **Schema:** remove migrations 0001 to 0040, add `0001_baseline.sql`, update the dev seed and `docs/database.md`.
3. **Stores:** credential and grant stores with schedule fields; sqlite tests.
4. **Services:** credential lifecycle, schedule evaluation, sponsor door copying, permissions. Table-driven tests for every schedule rule in §4.3, including window edges, overnight windows, DST days and an empty schedule.
5. **Transports:** admin REST and UI, gRPC and HTTP device mapping.
6. **Proto:** rename, `task proto:gen`, `task proto:check`.
7. **Firmware:** wording; `test:firmware:unit`.
8. **Docs:** CLAUDE.md hazards 1 to 3, the skills, `api.md`, `database.md`, `architecture.md`, `security.md`, `troubleshooting.md`; retire `member_lifecycle_plan.md`; `task docs:check`, `task ci:all`.
9. **Lovelace:** recreate the local database and re-enroll the test cards. Epiphany is the owner's.

## 6. Settled questions

1. **Sponsored grants are independent** of the sponsor once made (§4.6).
2. **Schedules are per day:** one Boolean per day with its own start and duration, at most 1440 minutes (§4.1, §4.3).

## 7. As built

Where the implementation differs from the sections above:

- **The card UID is `card_uid`.** "Credential ID" means only the opaque record ID, so the raw UID input is `card_uid` everywhere: `AccessRequest` field 2 (renamed in place, same number), the HMAC projection placeholder, the enroll request and firmware. The hashing helpers are `HashCardUID` and `ParseCardUID`.
- **Column names** keep the repo's existing style: `created_by_uuid`, `granted_by_uuid`, `archived_by_uuid`, `restored_by_uuid` and `revoked_by_uuid` name accounts; a sponsor-copied grant sets `granted_by_credential_id` instead.
- **`activated_at_ms` stays** on `credentials`: the first scan (or an account's activation) is still useful and is not about a person.
- **Routes** keep the door-scoped shape: `POST /admin/v1/doors/{door_id}/grants`, `DELETE .../grants/{credential_id}`, and `PUT .../grants/{credential_id}/schedule` for schedules. The console edits a schedule on its own page per grant.
- **No part of the card hash** is shown by the API or console; only the credential ID.
- **Accounts:** `admin_users` keeps its name; its `member_uuid` link, the link's console form and audit action, and the `door_auth.*_held`/`*_any` pairs are gone. `operator` keeps grant and revoke, now unscoped (`door_grant.grant`, `door_grant.revoke`).
- **Enrolling** takes the card UID and creates the credential with its hash in one write; the separate attach step and the retired approve route are gone.
- **Restore** brings each grant back with the schedule archiving revoked with it.
- **Firmware:** the PEU step is `AWAIT_NEW_CARD`, the decision event's log fingerprint field is `card_fingerprint`, and an unused default-role Kconfig option is removed.
- **Lint:** gosec's G101 ("hardcoded credentials") matches the word "credential", so credential permission, action and reason constants carry `//nolint:gosec // G101` comments, as the reason codes already did.

