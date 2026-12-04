# Portunus: Member Lifecycle and PEU Sponsor Plan

> **Superseded** by the [Credential model plan](credential_model_plan.md): Portunus stores credentials, not members. **Status: implemented** (all three phases: states, the access decision and the expiry worker; reactivate and restore; the PEU sponsor flow). See [Database: Member lifecycle states](database.md#credential-lifecycle-states) and [API: provision_credential](api.md#post-v1provision_credential). This plan is kept for its reasoning.

## 1. Why

Portunus's first deployment is a makerspace. Its members often go months without scanning and then come back, and the space is open to new members brought in by existing ones. Today's model fits neither:

- **Members can't come back.** The expiry worker marks a member `expired`, and nothing makes them active again. Their card can't be enrolled a second time either: the PEU answers `DUPLICATE_INACTIVE`, and the admin API refuses with `credential already assigned to an expired or archived member`.
- **Archived members can't be restored.** Archiving revokes a member's door grants, and there is no restore path. Only roles can be restored.
- **Enrollment needs an account at every step.** A capture waits for an account to approve it. The makerspace wants an existing member to sponsor a new one at the PEU, with every sponsor event recorded.

This plan replaces the member status model with five lifecycle states, adds sponsoring at the PEU for enrollment and for bringing back inactive members, and adds restore.

## 2. Decisions

| # | Decision |
|---|---|
| L1 | A member is in exactly one of five states: `created`, `pending_permission_assignment`, `active`, `inactive`, `archived` (§4.1). |
| L2 | **Disabled stays**, as an account's hold on any member, whatever their state. A disabled member is denied everywhere and can't sponsor or be sponsored. |
| L3 | **Members have no roles for now.** Roles belong to accounts (web UI access). What a member can open is still their per-door grants. Every new member starts as a guest: recorded, with no doors. |
| L4 | **Any `active` member can sponsor**, guests included, at a PEU: to enroll a new member, or to bring back a member who went inactive from not scanning. |
| L5 | **Every sponsor event is recorded**, refusals included, in the audit log with the sponsor, the member, the PEU and the result. |
| L6 | **A hard expiry needs an account.** A member whose hard expiry date passed can be reactivated only by an account with `member.reactivate`, which sets a new expiry. A sponsor can't undo a date an account chose. |
| L7 | **Reactivation restores the member's previous access.** Their grants are kept while they are inactive, and a reactivated member returns with them. |
| L8 | **Archiving happens after a set time in `inactive`.** It revokes the member's door grants and records that archiving revoked them. **Restore** (an account with `member.restore`) grants those doors again and returns the member to `pending_permission_assignment`, or to `created` if they had no doors. |
| L9 | Archived members stay in the main database for now. Moving them to an archive store is future work (§7). |
| L10 | Only an account with the access-editing permissions (`door_auth.grant_*`) gives a member doors. Sponsoring never grants a door. |

## 3. Ground rules

- **One phase, one PR**, each with tests and docs. Every PR passes `fmt:server:fix`, `vet:server`, `lint:server`, `test:server:race`, `docs:check` and `ci:server:smoke`; firmware PRs also pass `test:firmware:unit` and `:component`.
- **Read the skills first:** `access-control-change` for the decision and expiry worker, `credential-hashing` for the sponsor's and new member's UIDs, `proto-contract-change` for Phase 3, `sqlite-migration` for every schema change.
- **The access decision never fails open.** Every new state is an explicit deny or grant step in `decideMemberAccess`, tested with `PORTUNUS_ALLOW_ALL` off and a real hash secret. `TestAccess_FirmwareEnrolledCredential_IsGranted` keeps passing.
- **Proto is append-only** and every new string or bytes field gets a Nanopb `max_size`. A changed HMAC projection changes `proto/testdata/hmac_vectors.txt` on both sides in the same PR.
- **Records are kept.** No state change deletes a row; see [Records are kept](database.md#records-are-kept).

## 4. Design

### 4.1 States

| State | Meaning | Can open doors? |
|---|---|---|
| `created` | Recorded with a credential hash (by a PEU, or by an account), and has no active door grant | No: deny `member_created` |
| `pending_permission_assignment` | Has at least one active door grant and has not scanned successfully since it got them, or since it was reactivated or restored. A member reactivated with no grants left also waits here for an account to assign doors | Yes, at doors it holds |
| `active` | Has scanned successfully and is within every expiry limit | Yes, at doors it holds |
| `inactive` | A hard expiry date or the inactivity limit passed. Its grants are kept | No: deny `member_inactive` |
| `archived` | Inactive longer than the archive threshold, or archived by an account. Its grants were revoked | No: deny `member_archived` |

A member in `pending_permission_assignment` must be let in at a door it holds, because the first successful scan is what makes it `active`.

### 4.2 Transitions

| From | To | Trigger | Who | Audit action |
|---|---|---|---|---|
| (none) | `created` | PEU enrollment with a sponsor (§4.6) | sponsor | `member.sponsor_enroll` |
| (none) | `created` | Created in the web UI or REST | account | `member.create` |
| `created` | `pending_permission_assignment` | First active door grant | account | `door_auth.granted` + `member.state` |
| `pending_permission_assignment` | `created` | Its last active grant revoked | account | `door_auth.revoked` + `member.state` |
| `pending_permission_assignment` | `active` | Successful scan at a door it holds | system (decision) | `member.state` |
| `pending_permission_assignment` (with an active door grant) | `active` | Activated in the web UI, for example to make the first sponsor on a new database | account (`member.activate`) | `member.activate` |
| `active`, `pending_permission_assignment` | `inactive` | Hard expiry passed, or no successful scan within the inactivity limit | system (expiry worker) | `member.expire` (with the reason) |
| `inactive` (inactivity) | `pending_permission_assignment` | Sponsored at a PEU | sponsor | `member.sponsor_reactivate` |
| `inactive` (any reason) | `pending_permission_assignment` | Reactivated in the web UI; a hard expiry also needs a new date | account (`member.reactivate`) | `member.reactivate` |
| `inactive` | `archived` | Inactive longer than `PORTUNUS_MEMBER_ARCHIVE_AFTER_DAYS` | system (expiry worker) | `member.archive` (actor system) |
| `created` | `archived` | No door within `PORTUNUS_PENDING_TTL_DAYS` (today's stale-capture sweep) | system | `archive_stale_pending` |
| any but `archived` | `archived` | Archived in the web UI | account (`member.archive`) | `member.archive` |
| `archived` | `pending_permission_assignment` or `created` | Restored in the web UI | account (`member.restore`) | `member.restore` |

Reactivation and restore go to `pending_permission_assignment`, not straight to `active`, so the inactivity clock restarts and a successful scan confirms the member is back.

An `active` member whose last grant is revoked stays `active` and is denied `credential_not_authorized` at doors, as today. Losing every door doesn't move them back to `created`.

### 4.3 Schema

`member_access` is referenced by `door_authorizations` (`ON DELETE CASCADE`), `admin_users` and `access_events`, so rebuilding it is the trap migration `0024` fell into (see `0027`). The plan adds columns instead of rebuilding:

- `member_access.lifecycle_state TEXT NOT NULL DEFAULT 'created' CHECK (lifecycle_state IN (...the five...))`: the one state column from now on.
- `member_access.inactive_reason TEXT CHECK (inactive_reason IN ('hard_expiry', 'inactivity'))`: set on entering `inactive`, cleared on leaving it. L6 depends on it.
- `member_access.state_changed_at_ms`: when the member entered its current state. The archive threshold and the restarted inactivity clock use it.
- `member_access.sponsored_by_uuid` and `enrolled_at_module_id`: who sponsored the enrollment and at which PEU, kept on the row as well as in the audit log.
- `member_access.restored_at_ms` and `restored_by_uuid`, as roles have.
- `door_authorizations.revoked_reason TEXT CHECK (revoked_reason IN ('account', 'member_archived', 'door_retired'))`: lets restore find exactly the grants archiving revoked (L8).

The old `status` and `provisioning_status` columns stay, because SQLite can't drop a column with a CHECK constraint without a rebuild. They are no longer read or written; a trigger refuses writes to them so nothing drifts back to the old model. `docs/database.md` marks them retired.

**Migrating existing rows** (one migration, every row mapped, nothing removed):

| Today | Becomes |
|---|---|
| `provisioning_status = 'pending_authorization'` or `'incomplete'` | `created` |
| `status = 'active'`, approved, no active grant | `created` |
| `status = 'active'`, approved, has an active grant, never scanned (`last_access_at_ms` null) | `pending_permission_assignment` |
| `status = 'active'`, approved, has an active grant, has scanned | `active` |
| `status = 'expired'` | `inactive`, with `inactive_reason = 'hard_expiry'` if `expires_at_ms` has passed, otherwise `'inactivity'` |
| `status = 'archived'` | `archived` (grants revoked before this migration get no `revoked_reason`, so restore can't bring them back) |
| `status = 'suspended'` | No code sets it; any such row maps by the rules above with `enabled = 0`, so it stays blocked |

### 4.4 The access decision

`decideMemberAccess` keeps its order and replaces steps 2 and 4 (status and approval gate) with one state step:

1. Credential lookup (unchanged): `credential_not_found`.
2. **State:** `created` → `member_created`; `inactive` → `member_inactive`; `archived` → `member_archived`. `pending_permission_assignment` and `active` continue.
3. `!enabled` → `member_disabled` (unchanged).
4. Door grant checks (unchanged): `credential_not_authorized`, `authorization_revoked`, `authorization_expired`.
5. Grant `credential_allowed`.

On a grant, the existing `UpdateLastAccess` write also moves `pending_permission_assignment` to `active`, as one conditional update (`WHERE lifecycle_state = 'pending_permission_assignment'`). Like the last-access write today, a failure is logged and never changes or delays the decision.

New reasons (`member_created`, `member_inactive`) fit the 32-character Nanopb limit and go into the reasons tables in `database.md` and `api.md`. `member_pending`, `member_not_provisioned`, `member_expired` and `member_suspended` stay valid in old audit rows but are no longer produced.

### 4.5 Expiry worker

The `ExpiryWorker` sweeps change to:

- **Hard expiry:** `active` or `pending_permission_assignment` with `expires_at_ms` passed → `inactive` (`hard_expiry`).
- **Inactivity:** `active` or `pending_permission_assignment` with `inactivity_limit_days` set and no successful scan within it, counted from the latest of `last_access_at_ms` and `state_changed_at_ms` → `inactive` (`inactivity`).
- **Archive:** `inactive` for longer than `PORTUNUS_MEMBER_ARCHIVE_AFTER_DAYS` (default `7`) → `archived`, revoking grants with `revoked_reason = 'member_archived'`. `0` turns it off.
- **Stale `created`:** today's `PORTUNUS_PENDING_TTL_DAYS` sweep (default `7`), applied to `created`.

There is no default inactivity limit. A member has one only if an account sets `inactivity_limit_days` for them, usually when assigning their first door; without one, only a hard expiry date makes them inactive.

Each transition writes one audit entry per member, as `member.expire` does today.

### 4.6 The PEU sponsor flow

On the device:

1. **Arm:** a press of the arm button, or the PEU waits armed if it has none.
2. **Sponsor scans.**
3. **Member scans:** the new member, or the inactive member coming back. If it's the same card as the sponsor's, the PEU refuses and returns to step 2.
4. **Confirm:** the sponsor scans their card again. Pressing the arm button cancels, as does a timeout, and nothing is sent. Confirming by re-scanning works on a PEU with only a reader, which keeps the hardware flexible.
5. **Send** one request with both UIDs; show the result through `IFeedback`, whatever implements it (an LED, a speaker).

The FSM keeps its existing timeouts per stage. Each stage gets a feedback pattern, so a builder's PEU can show where it is.

**Wire contract** (`ProvisionCredentialRequest`, append-only; fields 6 and 7 stay reserved):

- `bytes sponsor_credential_uid = 8` (`max_size:10`).
- `bytes nonce = 9` (`max_size:16`) and `string requested_at = 10`, with the same replay check as access requests. Provisioning has no replay protection today; a replayed sponsor event could bring back a member who has since lapsed again.
- The HMAC projection becomes `provision|{module_id}|{hex(sponsor_uid)}|{hex(credential_uid)}|{nonce_hex}|{requested_at}`, with new vectors.
- New `ProvisionStatus` values: `ENROLLED`, `REACTIVATED`, `SPONSOR_NOT_ACTIVE`, `NOT_REACTIVATABLE` (hard expiry, archived, or disabled). The existing duplicate values stay for a member card already in use.

**On the server** (`ProvisionService`), both UIDs are hashed with `HashCredentialID`, never a second scheme:

| Sponsor | Member card | Result |
|---|---|---|
| Not `active`, disabled, or unknown | any | `SPONSOR_NOT_ACTIVE` |
| `active` | Unknown | New member in `created`, with `sponsored_by_uuid` and `enrolled_at_module_id`: `ENROLLED` |
| `active` | `inactive` from inactivity, enabled | Back to `pending_permission_assignment` with its grants, or with none if they all expired while it was away: `REACTIVATED` |
| `active` | `inactive` from hard expiry, `archived`, or disabled | `NOT_REACTIVATABLE` |
| `active` | `created`, `pending_permission_assignment` or `active` | The matching `DUPLICATE_*` status |

Every row of this table, refusals included, writes one audit entry (L5) with the sponsor's UUID, the member's UUID when there is one, the PEU's module ID and the result.

Once Phase 3 ships, a request without a sponsor is refused (`UNAUTHORIZED`). PEUs must be flashed with the new firmware before the server is upgraded.

### 4.7 Web UI and REST

- **Members list and page:** show the state, `inactive_reason`, and for a sponsored member the sponsor and PEU. Filters by state replace the status filter.
- **Activate** (pending members that hold a door, permission `member.activate`, admin and operator, migration 0040): makes the member active without waiting for its first scan, so it can sponsor at once. Added after Phase 3, when a fresh database had no active member to sponsor the first one.
- **Reactivate** (inactive members, permission `member.reactivate`, admin and operator): for a hard expiry it requires a new expiry date or "no expiry".
- **Restore** (archived members, permission `member.restore`, admin only): lists the doors archiving revoked and grants them again as new grant rows. Revoked rows stay as they are. Grants whose own expiry has passed are not restored, and the page says which.
- **Approve** goes away: assigning the first door (with the expiry and inactivity settings approval used to collect) is what moves `created` to `pending_permission_assignment`. The approve route stays for one release, returning `410 Gone` with a pointer to the door grant and to Activate.
- New permissions and the default inactivity limit are seeded by migration. REST routes mirror the UI: `POST /admin/v1/members/{uuid}/reactivate` and `/restore`.

## 5. Phases

### Phase 1: states, decision and worker (server)

- The §4.3 migration and the state mapping.
- `decideMemberAccess` and the `pending_permission_assignment` → `active` write (§4.4).
- The expiry worker sweeps and `PORTUNUS_MEMBER_ARCHIVE_AFTER_DAYS` (§4.5).
- PEU captures keep working unchanged, now creating `created` members; first door grant replaces approval.
- UI and REST show the new states.
- **Tests:**
  - every row of the migration table;
  - every state against the decision, with allow-all off;
  - the activation write failing never changes a grant;
  - each sweep, including the restarted inactivity clock;
  - the firmware-enrolled credential test.

### Phase 2: reactivate and restore (server)

- `revoked_reason` written by archiving, retiring and account revokes.
- Reactivate and restore in the UI and REST, with their permissions and audit entries.
- The duplicate-card refusal no longer blocks re-enrolling a member: the PEU and the UI point to reactivate or restore instead.
- **Tests:**
  - reactivation rules by reason (L6);
  - restore grants back exactly the doors archiving revoked, skipping expired ones;
  - both are audited.

### Phase 3: PEU sponsor flow (proto, server, firmware)

- Proto fields, the projection and its vectors, replay protection for provisioning (§4.6).
- `ProvisionService` sponsor logic and its audit entries.
- `ProvisioningFSM` stages, feedback patterns and confirmation, with host unit tests for each transition and timeout.
- `setup_firmware.md` documents the flow for builders.
- **Tests:**
  - every row of the sponsor table;
  - replayed and unsigned requests are refused;
  - the firmware side mirrors `provisioning_fsm.cpp` in a test that starts from raw UID bytes, as the credential-hashing skill requires.

## 6. Settled questions

1. **Inactivity limit:** no server default. It is set per member, by an account.
2. **Archive threshold:** `PORTUNUS_MEMBER_ARCHIVE_AFTER_DAYS` defaults to 7 days. It starts as an environment setting and can move to the console Settings page once the [log archiving plan](log_archive_plan.md)'s Phase 1 adds that page.
3. **Stale `created` members:** `PORTUNUS_PENDING_TTL_DAYS` keeps its 7-day default.
4. **A returning member with no doors left** goes to `pending_permission_assignment` and waits there for an account to assign doors.
5. **Confirmation at the PEU** is the sponsor scanning again; the arm button cancels.
6. **Existing data:** the first deployment starts with a fresh database once this plan and the module ID plan ship. The §4.3 migration still maps every existing row, because migrations run on every database, test ones included.

## 7. Deferred

- **Member roles** and copying a sponsor's access to a new member, until permission granting is reviewed.
- **Moving archived members to an archive store.** When it is planned, the main database must keep enough of each archived member (at least the credential hash and UUID) to refuse a second enrollment of the same card and to restore the member.
- **Per-module keys** for module authentication, a roadmap item of its own.

## 8. Related work

- [Module ID plan](module_id_plan.md): `ac-` and `pm-` module IDs. Independent of this plan.
- [Log archiving plan](log_archive_plan.md): sponsor and lifecycle audit entries are archived with the rest of the audit log.
