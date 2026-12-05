# Audit remediation plan

Status: approved 2026-12-04. Phases 0 and 1 done (#160, #161); Phase 2 in review (#162, and account archiving stacked on it).

The four audits ([database](01_database.md), [server](02_server.md), [firmware](03_firmware.md),
[gRPC](04_grpc.md)) were written on 2026-12-02 and 2026-12-03, before the credential model reset
(PR #159). Every finding was then checked again against `main` after the reset. This plan records
the owner's answers to the open questions in [business rules](business_rules.md#open-questions),
the decisions that follow from them, and the order in which the open findings are fixed.

The audits stay as dated snapshots. Progress is tracked here, in the [finding tracker](#finding-tracker).

## Contents

- [Decisions](#decisions)
- [Phases](#phases)
- [Backlog](#backlog)
- [Finding tracker](#finding-tracker)
- [Verification](#verification)

## Decisions

From the owner's answers, 2026-12-04.

| Q | Decision | What changes |
|---|---|---|
| Q1, Q2 | Obsolete. A credential is the card; there is no step that attaches a card to anything | CRED-03 and CRED-04 retired |
| Q3 | Removal means archiving, always audited, and can be undone. The three system roles and the bootstrap `admin` account cannot be archived | Credentials and console accounts can be archived and restored. Modules and doors stay permanent, as today (revoked and retired). An archived card stays bound to its credential: to reuse the card, restore that credential |
| Q4 | `archived` is the hold; nothing archived can gain access until restored | `credentials.enabled` is dropped. Account disable and enable become archive and restore. Modules keep `enabled`, which marks a discovered module, not a hold |
| Q5 | No records of module IDs that are not chip form, for now | IDs that are not `ac-` or `pm-` plus 12 lowercase hex digits are refused before anything is stored |
| Q6 | Archiving something already archived is refused. A record that is archived in one place and not in another must raise an error and be treated as archived | Re-archive returns an error. The decision and the sweep check consistency: deny, log at ERROR, count it on `/admin/v1/health` |
| Q7 | Check at scan time and keep the sweep | A scan denies a credential past its hard expiry or inactivity limit and makes the state change itself, with the same guarded update the sweep uses, so the two cannot race. The sponsor check at a PEU does the same |
| Q8 | Keep logs forever, but move them out of the main database after an admin-set age, default 90 days | Build the [log archive plan](../log_archive_plan.md) with 90-day defaults instead of off |
| Q9 | Wanted, low priority | Backlog: database-level immutability and a hash chain for evidence tables |
| Q10 | Audit everything about permissions, access, sign-in and sign-out, and system reconfiguration | Sign-ins, failed sign-ins, lockouts, the first-run admin account and startup configuration are audited |
| Q11 | Only a console account with the right permission brings back a lapsed credential | The PEU sponsor reactivation path is removed |
| Q12 | The sponsor sees the doors they hold, chooses which to hand on, and each chosen door is copied with all of the sponsor's limits for it | The PEU gets a screen and buttons ([Phase 8](#phase-8-peu-door-picker)). A copied grant keeps the sponsor's schedule and expires no later than the sponsor's grant or the sponsor's credential, whichever ends first. The new credential's own expiry and inactivity limit stay unset, for an account to set |
| Q13 | Password reset is its own permission; an admin may reset another admin | New `admin_user.reset_password` permission, held by `admin` by default |
| Q14 | An admin change fails if its audit entry cannot be written after several attempts | The audit entry is written in the same database transaction as the change. The transaction is retried on transient errors and the action fails if it still cannot commit, so no change is ever kept without its audit entry |
| Q15 | Forced-door and held-open alarms are wanted later; the action (email or other) is undecided | Backlog |
| Q16 | A sponsor's card UID is enough. The sponsor's confirming scan must match the first scan | Already built: the PEU compares the two scans and cancels on a mismatch (`provisioning_fsm.cpp`, `same_card`). Rule confirmed |

## Phases

One pull request per phase, each from `main`. Every phase passes the checks in
[Verification](#verification).

### Phase 0: Docs of record

This plan; statuses in [business rules](business_rules.md); `docs_check.py` knows this file is a plan.

### Phase 1: Door safety

- **Late grant opens the door for the next card** (FW-LOG-01, GRPC-LOG-01). The read event,
  `server_comm` and the decision event carry a request ID (the access nonce). The FSM acts only on
  a decision whose ID matches the read it is waiting on, and drops reads older than the decision
  timeout. The Kconfig help that says a late grant is ignored becomes true.
- **Expiry at scan time** (DB-BL-01, Q7), in the access decision and the PEU sponsor check.
- **PEU reply too long** (GRPC-CON-01). Shorten the `detail` strings and test that every one fits
  the Nanopb buffer.
- **Strike pin unconfigured during boot** (FW-HAL-01). Drive the strike locked first thing in
  `app_main` and hold it across a halt.
- **A halted module never comes back** (FW-AV-01). Halts restart the module after a delay.

### Phase 2: Credential lifecycle

A new migration (the baseline is never edited once deployed):

- drop `credentials.enabled` (Q4); account archive and restore replace disable and enable (Q3);
- lifecycle checks and transition triggers in the database (DB-INT-01);
- no-delete triggers on `credentials`, `admin_users` and `door_grants` (DB-INT-03);
- refuse re-archive and add the consistency check (Q6, DB-BL-02);
- remove PEU reactivation (Q11);
- cap a copied grant's expiry at the sponsor's credential expiry (Q12);
- move the checks that run before the write transaction into it (DB-INT-04).

CLAUDE.md hazards 2 and 3 change with the code in this phase.

### Phase 3: Audit and accounts

- Audit entries written in the change's own transaction, with retry (SRV-ARCH-01, Q14).
- Audit sign-ins, failures, lockouts, the first-run account and startup configuration
  (SRV-AUTH-01, Q10), and refused actions, 403s included (SRV-ARCH-03).
- A JSON shape for every audit action's details (DB-REC-03).
- `admin_user.reset_password` (Q13); archive and restore permissions replace the enable and
  disable ones (SRV-RBAC-02).
- The login limiter counts an attempt before checking the password (SRV-AUTH-02).
- The last-admin rule runs inside the write and counts future expiries (DB-BL-03, SRV-RBAC-01).

### Phase 4: Device link

- Refuse module IDs that are not chip form before storing anything, and keep them out of the
  device-auth monitor (DB-SEC-02, SRV-DEV-05, Q5).
- Message size and stream limits on gRPC, timeouts on HTTP (GRPC-SEC-01, SRV-CFG-03).
- Keep each nonce until its timestamp can no longer be accepted (SRV-DEV-02).
- Heartbeat sequence must increase (SRV-DEV-03).
- Sign `door_closed` and the heartbeat health fields, with new shared vectors (SRV-DEV-04,
  GRPC-INT-01).
- One status code convention for unknown modules (GRPC-OPS-01).
- A deadline that crosses the link, so the server does not log a grant the module gave up on
  (GRPC-AUD-01).

### Phase 5: Server hardening

- Every fatal startup check before the first database write (SRV-CFG-01).
- Secret length and distinctness; allow-all in `ci` only on loopback (SRV-CFG-02).
- Pin the Go toolchain and run the vulnerability check before deploy (SRV-TOOL-01).
- Health needs a permission (SRV-RBAC-04).
- Cross-origin protection and a JSON content type on REST (SRV-AUTH-03).
- Card UID hashing moves out of the HTTP layer into the service (SRV-ARCH-02).
- The first-run password file is removed when that password is first changed (SRV-DEP-03).
- Session tokens stored as hashes (DB-SEC-01).
- `secure_delete`, an index for the grant lookup, `synchronous=FULL`, migration checksums, a
  check on permission names, and dropping the unused `access_events.policy_version`
  (DB-SEC-03, DB-OPS-01, DB-OPS-03, DB-OPS-04, DB-INT-05, DB-INT-06).

### Phase 6: Log archive

Build the [log archive plan](../log_archive_plan.md), with both thresholds defaulting to 90 days
(Q8, DB-REC-02). One PR per phase of that plan: phases 1 (nightly runner, Settings page),
2 (archive files and the job) and 3 (restore, lock file, compaction) are done. The Pi latency
check during a large run (plan S15) is still to be measured on epiphany.

### Phase 7: Test infrastructure and firmware hygiene

- The hardware network tier uses the current routes and an `ac-` module (GRPC-TEST-01).
- The deployable prod image does not depend on an untracked file (FW-BLD-01).
- The card log fingerprint is keyed or logged only at DEBUG (FW-SEC-03).
- The firmware reports a real version (FW-SEC-02, version part).
- The comm task is watched where it cannot legitimately block (FW-OPS-01).

### Phase 8: PEU door picker

Shipped in two PRs. Without a picker a sponsor still hands on all of their doors, with the Phase 2
expiry cap.

- **8a, contract and server (#171):** `ListSponsorDoors` returns the sponsor's doors (names, in a
  stable order, at most 32) with a digest, signed over the request's nonce. The provision request
  carries the picked rows (`door_mask`) and that digest, both in its signed projection, with new
  shared vectors. Inside the enrollment write the server rebuilds the list and copies only the
  picked doors; a different digest refuses with `DOORS_CHANGED`.
- **8b, firmware:** an ILI9341 screen and XPT2046 touch panel (the owner's choice: a 2.8 inch
  320x240 board, one arm button) behind new `IDisplay` and `ITouch` interfaces, on the reader's
  SPI bus; absent hardware means no picker and the copy-all behavior. The sponsor picks doors
  right after their first scan, before the new card (the plan had it after the new card; the
  server checks the same either way). The confirming scan still must match the first sponsor
  scan (Q16). The PEU verifies the list's signature before showing it. Wiring, settings and
  calibration: [PEU door picker](../peu_door_picker.md).

## Backlog

Not scheduled:

- Evidence tables immutable in the database, with a hash chain (Q9, DB-REC-01).
- Forced-door and held-open alarms and notifications (Q15, FW-LOG-02).
- Per-module identity: a key or certificate per module (SRV-DEV-01).
- Separate listener for the console (SRV-CFG-04).
- Over-the-air updates with rollback protection (FW-SEC-02).
- Secure boot, flash and NVS encryption, closed debug ports (FW-SEC-01).
- A read connection pool beside the single writer (DB-OPS-02).
- Automated, encrypted, restore-tested backups (DB-OPS-05).
- A memory limit in the systemd unit (SRV-DEP-02).

Owner actions: update the desktop's Go to 1.27.4 or later (SRV-TOOL-01, SRV-DEP-01); install the
hardened unit on epiphany and redeploy after Phases 1 and 2 (SRV-DEP-01, SRV-DEP-02).

## Finding tracker

State after the credential model reset, checked against `main` on 2026-12-04.
**Open**, **partial**, **fixed**, **obsolete** or **info**; the phase that closes it.

### Database

| Finding | State | Phase | Note |
|---|---|---|---|
| DB-BL-01 | fixed | 1 |  |
| DB-BL-02 | fixed | 2 |  |
| DB-BL-03 | fixed | 2, 3 | Archive, role and expiry changes check the last-admin rule inside their write |
| DB-INT-01 | fixed | 2 | Migration 0003 |
| DB-INT-02 | fixed | 2 | Archived cards are reused by restoring the credential (Q3) |
| DB-INT-03 | fixed | 2 | Migration 0003 |
| DB-INT-04 | fixed | 2 | Checked again inside the write; migration 0004 |
| DB-INT-05 | partial | 5 | Migration 0007 refuses undefined permissions; the admin role is still guarded in Go only, and setting permissions still replaces rows (delete-path backlog) |
| DB-INT-06 | fixed | 5 | `access_events.policy_version` dropped (migration 0007) |
| DB-REC-01 | open | backlog | Q9 |
| DB-REC-02 | fixed | 6 | Nightly archive to yearly files (90-day default), verified copies, host restore |
| DB-REC-03 | fixed | 3 | Migration 0006: new details must be a JSON object; changes record previous values. Older plain-text entries stay as written |
| DB-SEC-01 | fixed | 5 | Sessions keyed by SHA-256 of the token |
| DB-SEC-02 | fixed | 4 | Non-chip module IDs are refused on every device path before anything is recorded |
| DB-SEC-03 | fixed | 5 | `secure_delete(1)` in the DSN |
| DB-SEC-04 | info | | |
| DB-OPS-01 | fixed | 5 | Migration 0007 grant indexes |
| DB-OPS-02 | open | backlog | |
| DB-OPS-03 | fixed | 5 | `synchronous(FULL)` |
| DB-OPS-04 | fixed | 5 | `schema_migrations.sha256`, verified at startup |
| DB-OPS-05 | partial | backlog | Backup procedure now documented |

### Server

| Finding | State | Phase | Note |
|---|---|---|---|
| SRV-TOOL-01 | fixed | 5 | `toolchain go1.27.4`; deploy:server runs govulncheck first (no CI workflow change) |
| SRV-TOOL-02 | info | | |
| SRV-CFG-01 | fixed | 5 | Checks, TLS and both listeners before db.Open; first writes after wiring checks; workers after serving |
| SRV-CFG-02 | fixed | 5 | prod: secrets of 32+ characters that differ; ci: allow-all only on loopback |
| SRV-CFG-03 | fixed | 4 | HTTP read 15 s, write 30 s, idle 120 s; gRPC limits as GRPC-SEC-01 |
| SRV-CFG-04 | open | backlog | |
| SRV-RBAC-01 | fixed | 3 | Only admins with no expiry count toward the last-admin rule |
| SRV-RBAC-02 | fixed | 3 | `admin_user.reset_password` (migration 0006); archive replaced disable |
| SRV-RBAC-03 | obsolete | | Held-scope grants were removed |
| SRV-RBAC-04 | fixed | 5 | Health needs `module.list` |
| SRV-AUTH-01 | fixed | 3 | `admin_user.login`, `admin_user.login_failed` (with lockouts), first-run account |
| SRV-AUTH-02 | fixed | 3 | Attempts count before the bcrypt compare |
| SRV-AUTH-03 | fixed | 5 | `http.CrossOriginProtection`; admin REST bodies must be JSON |
| SRV-DEV-01 | open | backlog | |
| SRV-DEV-02 | fixed | 4 | Nonces kept until requested_at + window |
| SRV-DEV-03 | fixed | 4 | Server challenge in each heartbeat reply, signed into the next heartbeat (user chose it over a sequence check) |
| SRV-DEV-04 | fixed | 4 | Every request field is in its projection; new vectors |
| SRV-DEV-05 | fixed | 4 | Non-chip IDs count as one "unknown" entry; log at powers of two |
| SRV-ARCH-01 | fixed | 3 | `AuditStore.Atomic`: the entry is written in the change's transaction, busy writes retried |
| SRV-ARCH-02 | fixed | 5 | `CredentialService.EnrollCard`; httpapi and AdminService hold no hash secret |
| SRV-ARCH-03 | fixed | 3 | Account and role refusals carry reasons; guard 403s on changes are `request.forbidden` |
| SRV-DEP-01 | open | owner | |
| SRV-DEP-02 | partial | backlog, owner | The unit in `setup_server.md` is hardened; no memory limit; epiphany not yet updated |
| SRV-DEP-03 | fixed | 5 | The server removes the file when admin changes that password |
| SRV-DEP-04 | info | | |

### Firmware

| Finding | State | Phase | Note |
|---|---|---|---|
| FW-SEC-01 | open | backlog | |
| FW-LOG-01 | fixed | 1 |  |
| FW-HAL-01 | fixed | 1 | Bench-checked, both strike polarities |
| FW-AV-01 | fixed | 1 |  |
| FW-LOG-02 | open | backlog | Q15 |
| FW-SEC-02 | partial | 7, backlog | Version from git (`0.1.0-<commit>`); OTA in backlog |
| FW-BLD-01 | fixed | 7 | Tracked `access_module/boards/` overlays; prod builds need `BOARD`; CI compiles every board |
| FW-OPS-01 | fixed | 7 | Comm task liveness counter, 120 s stall restarts the module |
| FW-SEC-03 | fixed | 7 | Fingerprints keyed with a random per-boot key |
| FW-SEC-04 | info | | |
| FW-BLD-02 | fixed | | Removed with the credential rename |
| FW-POS-01 | info | | |

### gRPC

| Finding | State | Phase | Note |
|---|---|---|---|
| GRPC-LOG-01 | fixed | 1 |  |
| GRPC-SEC-01 | fixed | 4 | 4 KiB messages, 4 streams a connection, 256 connections, unsigned calls refused before the read |
| GRPC-TEST-01 | fixed | 7 | Current routes, an `ac-` module, the heartbeat challenge; `task test:hw:server` in `ci:server` runs the server setup and a grant without a board. Bench rerun pending |
| GRPC-AUD-01 | partial | 4 | Firmware sends grpc-timeout and the server skips a gone caller; reporting whether a decision was acted on is still open |
| GRPC-INT-01 | fixed | 4 | As SRV-DEV-04 |
| GRPC-CON-01 | fixed | 1 |  |
| GRPC-OPS-01 | fixed | 8 | The PEU reads gRPC `NOT_FOUND` (the server's answer for an unknown module, on provision and the door list) as "not commissioned" and shows it; the server's status codes are unchanged |
| GRPC-POS-01 | info | | |

## Verification

Each phase runs `task fmt:server:fix`, `vet:server`, `lint:server`, `test:server:race` and
`docs:check`; `proto:check` when the proto changes; `test:firmware:unit` and
`test:firmware:component` when firmware changes; and `task ci:all` before its pull request.
Credential and decision tests run with allow-all off and a real hash secret, and
`TestAccess_FirmwareEnrolledCredential_IsGranted` keeps passing. Phase 1 adds a component test
for the late grant and repeats the bench run from the gRPC audit (B2), which must now deny.
