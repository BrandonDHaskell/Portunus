# Portunus: Log Archiving Plan

> **Status: planned, not started.** This plan describes future work. Until it ships, `access_events` and `audit_log` are kept in the main database forever, and heartbeats are the only records Portunus ever removes (see [Database: heartbeat pruning](database.md#heartbeat-pruning)).

## 1. Why

Portunus keeps every record. Nothing is deleted: modules are revoked and doors retired permanently, members and roles are archived and can be restored, and door grants are revoked with their rows kept. The one exception is heartbeat telemetry, which the heartbeat pruner removes after `PORTUNUS_HEARTBEAT_RETENTION_DAYS`.

That leaves two tables that grow without bound:

| Table | Grows with | Read by |
|---|---|---|
| `access_events` | every badge at every door | access log page, member/door/module Activity panels, dashboard denial counts |
| `audit_log` | every console change and system action | audit log page, History panels |

Keyset paging (Admin UI v1, Phase 0) keeps the log pages fast at any size, but the database file, its backups and its pre-deploy snapshots keep growing, which matters on a Raspberry Pi with an SD card or small SSD.

Archiving moves old log rows into a separate archive database file. Nothing is lost: every row is copied and verified before it leaves the main database, every run is audited, and archived rows can be read and restored.

## 2. Settled decisions

| # | Decision |
|---|---|
| S1 | Retention means **archiving to a separate archive file** (option A, chosen 2026-12-02). Rows are never dropped. |
| S2 | Heartbeats stay as they are: pruned by `HeartbeatPruner`, not archived. |
| S3 | Archiving is **off by default**. Unset or `0` keeps everything in the main database, as today. |
| S4 | Archived records can be **restored** to the main database, and every archive and restore is audited. |
| S5 | The server **refuses an archive file whose schema it does not know**, as it does for the main database. Offline tools never create or migrate either file, and any secret a tool produces goes to a file, never stdout. |
| S6 | The project docs cohesion pass (Phase 0) is part of this plan. |

## 3. Ground rules

These carry over from the Admin UI v1 plan.

- **One phase, one PR**, each with its tests and docs. Every PR passes `fmt:server:fix`, `vet:server`, `lint:server`, `test:server:race`, `docs:check` and `ci:server:smoke`.
- **Layering:** handlers call services; services call store interfaces; only `store/sqlite` touches SQL; every write goes through `db.Worker`.
- **The access decision is untouched.** Archiving must never block or slow `AccessService.Decide`, and a failed archive run must never affect a door. Archive work runs in small batches so the single writer is never held for long.
- **Fail safe, not open:** on any doubt (a copy that does not verify, an archive file that will not open, an unknown schema) a run stops and leaves the rows in the main database.
- **Every route is permission-gated and every mutation audited.**

## 4. Design

### 4.1 The archive file

- A separate SQLite file under `PORTUNUS_LOG_ARCHIVE_DIR` (default: an `archive/` directory beside the main database), owned by the `portunus` user with mode `0640`, like the database.
- It holds `access_events` and `audit_log` tables with the same columns as the main tables, keyed by the **original** `access_event_id` and audit `id`, plus `archived_at_ms` and the archive run's ID. It has no foreign keys: it must stand on its own, and modules, doors and members are referenced by ID as text.
- It carries its own `schema_migrations` table and its own embedded migrations, checked with the same `CheckSchema` rules as the main database (S5).
- Indexes match the reads in §4.4: `received_at_ms` for access events; `(occurred_at_ms, id)` and the filter indexes for audit entries.

**Open decision D1:** one archive file per calendar year (bounded files, easy to copy off-host and to retire to cold storage) or a single file (simpler reads). Recommendation: one file per year.

### 4.2 The archive run

A background `LogArchiver`, shaped like `HeartbeatPruner`, runs at startup and then every `PORTUNUS_LOG_ARCHIVE_INTERVAL_HOURS`. Each run moves rows older than `PORTUNUS_LOG_ARCHIVE_AFTER_DAYS` in batches of a few hundred rows:

1. **Copy:** attach the archive file and insert the batch into it with `INSERT OR IGNORE` on the original key, then commit.
2. **Verify:** read the batch back from the archive and compare the row count and a SHA-256 over the rows' canonical content with the main database's copy.
3. **Remove:** only if verification passed, delete exactly those rows from the main table, in a write that re-checks they are unchanged.

The steps are separate commits on purpose. The main database runs in WAL mode, and SQLite does not make a transaction atomic across attached WAL databases. So the design never relies on that: a crash after step 1 leaves the rows in both files, and the next run's `INSERT OR IGNORE` and verify make it idempotent. A row is never removed from the main database unless the archive has been shown to hold an identical copy.

Each run writes one `log.archive` audit entry (actor `system`) with:

- the tables;
- the row counts;
- the oldest and newest timestamps moved;
- the archive file name;
- the batch hashes.

A failed run writes a `failure` entry with a reason. These entries are audit rows like any other and are archived in their turn, years later.

**Open decision D2:** one threshold for both logs, or separate ones (`..._ACCESS_AFTER_DAYS`, `..._AUDIT_AFTER_DAYS`). Recommendation: separate, since audit entries are few and often wanted for longer.

**Open decision D3:** a minimum threshold. Recommendation: refuse values under 90 days at startup, so dashboard windows, recent investigations and History panels always read live data.

### 4.3 Configuration

| Variable | Default | Purpose |
|---|---|---|
| `PORTUNUS_LOG_ARCHIVE_AFTER_DAYS` (or per-log, D2) | `0` | Archive rows older than this; `0` keeps everything in the main database |
| `PORTUNUS_LOG_ARCHIVE_DIR` | `archive/` beside the database | Where archive files live |
| `PORTUNUS_LOG_ARCHIVE_INTERVAL_HOURS` | `24` | How often the archiver runs |

Prod `config.Validate()` checks that the directory exists and is writable when archiving is on, and refuses a threshold below the minimum (D3).

### 4.4 Reading archived records

- **Log pages and panels:** the access log, the audit log and the Activity and History panels read the main database. When their filters reach back past the archive threshold, they say that older records are archived and link to the archive view.
- **Archive view:** read-only pages for archived access events and audit entries, with the same filters and keyset paging. They are gated by the existing `access_log.list` and `audit_log.list` permissions and read the archive file opened read-only (`mode=ro`).
- **Dashboard:** its counts cover recent windows only, so it is unaffected.

**Open decision D4:** a console archive view, or a host CLI only (`portunus-server archive query`). Recommendation: the console view, since the archive must stay usable without shell access.

### 4.5 Restore

`portunus-server archive restore --db --archive --from --to [--table]` copies the selected rows back into the main database under their original keys, verifies them the same way, and records a `log.restore` audit entry with actor `cli`, the OS user and host, as `admin reset-password` does. Restored rows are left in the archive too, so a restore never loses anything. A later run sees they are already archived and does not copy them again.

The restore command refuses to run while the server holds the database. It never creates or migrates either file (S5).

**Open decision D5:** restore from the CLI only, or also from the console. Recommendation: CLI only for now, because a restore is rare and large.

### 4.6 Space

Deleting rows frees pages inside the SQLite file for reuse but does not shrink the file. The plan adds a maintenance task (`task db:compact`, server stopped) that runs `VACUUM`, documented with the backup procedure. Removing rows never renumbers `access_event_id`: it is `INTEGER PRIMARY KEY AUTOINCREMENT`, so the archive keys stay stable.

### 4.7 Integrity (later)

The IEC 62443 gap analysis lists the on-host audit log as mutable (gap G6). Archive files make that no better and no worse. An optional later phase can add a hash chain across archive runs (each run's `log.archive` entry includes the previous run's hash), so tampering with an archive file is detectable. Shipping archive files to an off-host collector belongs to that gap's own work.

## 5. Phases

### Phase 0: docs cohesion pass (docs only)

Bring every project doc in line with the records-kept policy and with Admin UI v1, before the archive work changes them again.

1. **State the policy once.** Add a "Records are kept" section to `database.md`, covering:
   - what is permanent (modules and doors);
   - what is archived and can be restored (members and roles);
   - what is revoked with its row kept (door grants);
   - the one exception (heartbeats).

   `security.md`, `architecture.md`, `api.md` and `getting_started.md` link to it instead of restating it.
2. **Fix statements that are now wrong or misleading:**
   - **`database.md` foreign key behavior:** it describes deleting `member_access` and `admin_users` rows, which no code path does.
   - **`security.md` "Lapsed link":** it says grant scope closes through `ON DELETE SET NULL`, which cannot fire because members are never deleted. Describe the real check in `checkHeldScope`.
   - **`database.md`:** "`access_events` are retained indefinitely by the current implementation" becomes a statement of policy that links here.
   - **`api.md` `DELETE /admin/v1/doors/{door_id}/authorizations/{member_uuid}`:** say that it revokes the grant and keeps the row. The route stays, for API compatibility.
   - **"Soft-delete":** replace with "revoke" throughout, so the docs use one term for one thing.
3. **Cover Admin UI v1 everywhere it belongs.** Check that `architecture.md`, `getting_started.md`, `README.md` and `troubleshooting.md` reflect:
   - the dashboard;
   - the access and audit logs;
   - the host password-reset command;
   - the lifecycle flows;
   - the list filters;
   - role archiving;
   - the schema check at startup.

   Fix stale counts and names.
4. **Consistent terms and settings** across all docs and `README.md`:
   - one name per thing (console account and admin user; provisioning console and PEU);
   - environment variables and defaults that match `config` and each other (`api.md` and `setup_server.md` both list them).
5. **Historical documents** (`grpc_implementation_plan.md`, `iec62443_gap_analysis.md`): fix only statements that are now factually wrong.
6. **Deletions found in the docs that the code really performs** are described accurately and added to the delete-path audit, not changed here. These are console sessions, and role permission rows when a role's permissions are saved.

### Phase 1: archive file foundation

- Archive schema, embedded migrations, open and `CheckSchema` for the archive file.
- Configuration and `Validate()` rules.
- Nothing moves yet.
- **Tests:**
  - the schema applies;
  - an unknown archive schema is refused;
  - the configuration is validated.

### Phase 2: the archiver

- `LogArchiver` with copy, verify and remove, batched through `db.Worker`, with `log.archive` audit entries.
- Off by default.
- **Tests:**
  - every row is moved exactly once;
  - a crash between copy and remove (simulated) loses and duplicates nothing;
  - a verification mismatch removes nothing;
  - `Decide` latency is unaffected under a long run (race and timing tests);
  - the audit entries record what they should.

### Phase 3: reading the archive

- The archive notice on the log pages and panels, and the read-only archive view (or the CLI, D4).
- **Tests:**
  - paging through archived rows returns each row once;
  - each view is gated by its permission;
  - the file is opened read-only.

### Phase 4: restore and operations

- `portunus-server archive restore`.
- `task db:compact`.
- Backup, deploy-snapshot and recovery docs that include the archive directory.
- Troubleshooting entries.
- **Tests:**
  - a restore round trip leaves both copies identical;
  - restore refuses while the server runs;
  - restore records its audit entry.

### Phase 5 (optional): integrity chain

Hash chain across archive runs (§4.7).

## 6. Related work

- **Delete-path audit** (separate): find every code path that removes records (known so far: console sessions, and role permission rows on save) and turn each into a kept record, heartbeats excepted. Phase 0 documents these paths but does not change them.
- **REST list pagination** (separate): the admin REST list endpoints still return every row.

## 7. Open decisions

| # | Question | Recommendation |
|---|---|---|
| D1 | One archive file per year, or one file | Per year |
| D2 | One threshold or one per log | One per log |
| D3 | Minimum threshold | 90 days, refused below at startup |
| D4 | Console archive view or CLI only | Console view |
| D5 | Restore from the CLI only, or also the console | CLI only for now |
