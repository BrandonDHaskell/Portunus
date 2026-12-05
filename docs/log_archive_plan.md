# Portunus: Log Archiving Plan

> **Status: in progress.** Phase 0 is done (the "Records are kept" section in `database.md`), and Phase 1 (the nightly runner and the Settings page) has shipped. Until Phase 2 ships, `access_events` and `audit_log` are kept in the main database forever, and heartbeats are the only records Portunus ever removes (see [Database: heartbeat pruning](database.md#heartbeat-pruning)).
>
> **Changed by the audit remediation (Q8, 2026-12-04):** archiving is on by default, at **90 days** for both logs (S3 and §4.4 below said off). The start-time route is `PUT /admin/v1/settings/nightly-start-time` and its setting `nightly_start_time`, since the time starts every nightly job, not only archiving.

## 1. Why

Portunus keeps every record. Nothing is deleted:

- modules are revoked and doors retired, permanently;
- members and roles are archived (roles can be restored; members cannot yet);
- door grants are revoked, with their rows kept.

The one exception is heartbeat telemetry, which the heartbeat pruner removes after `PORTUNUS_HEARTBEAT_RETENTION_DAYS`.

That leaves two tables that grow without bound:

| Table | Grows with | Read by |
|---|---|---|
| `access_events` | every badge at every door | access log page, member/door/module Activity panels, dashboard denial counts |
| `audit_log` | every console change and system action | audit log page, History panels |

Keyset paging (Admin UI v1, Phase 0) keeps the log pages fast at any size, but the database file, its backups and its pre-deploy snapshots keep growing. That matters on a Raspberry Pi, whose SSD or SD card is small.

This plan adds a **nightly job** that moves old log rows into **one archive file per year**. Nothing is lost: every row is copied and verified before it leaves the main database, every run is audited, and archived rows can be restored from the command line.

## 2. Decisions

| # | Decision |
|---|---|
| S1 | Retention means **moving old rows to an archive file**, never dropping them. |
| S2 | Heartbeats stay as they are: pruned by `HeartbeatPruner`, not archived. |
| S3 | Archiving is **on by default at 90 days** (changed from off by audit Q8). A threshold of `0` keeps everything in the main database. |
| S4 | **A nightly batch job** does the work, inside the server. Its **start time is set in the console**. There is no continuous archiver and no second live database. |
| S5 | **One archive file per calendar year**, a SQLite file the nightly job appends to. The server opens it only during the job, to append, and never queries it for anything else. |
| S6 | **The archive keeps what it receives forever.** Nothing ever leaves an archive file. A past year's file can be copied to cold storage. |
| S7 | **Separate thresholds:** door events and audit entries each have their own age setting. |
| S8 | **Minimum threshold: 30 days.** The server refuses a lower non-zero value at startup. |
| S9 | **No viewing of archived records** for now. The live log pages say when older records have been archived. |
| S10 | **Restore is command line only**, and every restore is audited. |
| S11 | The start time is changed under a **new `settings.edit` permission**, admin role only, and every change is audited. |
| S12 | The server **refuses an archive file whose schema it does not know**, as it does for the main database. Offline tools never create or migrate either file, and any secret a tool produces goes to a file, never stdout. |
| S13 | The project docs cohesion pass (Phase 0) is part of this plan. |
| S14 | **The server runs in UTC.** The start time is a UTC time. |
| S15 | **A run has a time limit of 3 hours.** Rows it does not reach wait for the next night. The limit stands only if door decisions and heartbeats are not measurably slowed during a run (Phase 2); otherwise the process and schedule are reviewed. |
| S16 | **Restore and `admin reset-password` refuse to run while the server is running**, detected through a lock file the server holds. |
| S17 | **Restored rows are archived again** by the next run if they are still past the threshold. This is documented; the admin decides how to proceed (for example, raise or turn off the threshold first). |

## 3. Ground rules

These carry over from the Admin UI v1 plan.

- **One phase, one PR**, each with its tests and docs. Every PR passes `fmt:server:fix`, `vet:server`, `lint:server`, `test:server:race`, `docs:check` and `ci:server:smoke`.
- **Layering:** handlers call services; services call store interfaces; only `store/sqlite` touches SQL; every main-database write goes through `db.Worker`.
- **The access decision is untouched.** The main database is opened with a single connection (`SetMaxOpenConns(1)` in `db/open.go`), so any long statement on it makes every request wait, `AccessService.Decide` included. The nightly job therefore touches the main database only in short, indexed batches, and never `ATTACH`es the archive file to the main connection.
- **Fail safe, not open:** on any doubt the job stops and leaves the rows in the main database. Examples: a copy that does not verify, an archive file that will not open, an unknown schema. A failed job never affects a door.
- **Every route is permission-gated and every mutation audited.**

## 4. Design

### 4.1 The nightly job

A `NightlyJobs` runner is constructed in `main.go` beside `HeartbeatPruner`.

- **Schedule:** it sleeps until the next start time, runs the archive job, then sleeps again.
- **Time zone:** the server runs in UTC, and the start time is a UTC time, as `HH:MM`. Default `02:00`. The console labels it as UTC. Scheduling is computed in UTC whatever the host's zone, so there are no daylight-saving gaps or repeats.
- **Time limit:** a run stops after 3 hours, between batches, and records the result `incomplete`. The remaining rows wait for the next night (S15).
- **Missed nights:** if the server is down at the start time, nothing runs until the next night. Rows simply wait in the main database, which is safe, and it keeps the work out of working hours.
- **Change of start time:** saving a new start time in the console reschedules the runner straight away, with no restart.
- **One run at a time:** a run that is still going at the next start time is not started twice.
- **Shutdown:** shutdown cancels the run between batches, which is safe (§4.3).

The runner is general: later overnight jobs can be added to it. The heartbeat pruner stays as it is for now.

### 4.2 The archive files

- **Name and place:** `portunus-archive-YYYY.db` under `PORTUNUS_LOG_ARCHIVE_DIR`. The default is an `archive/` directory beside the main database.
- **Ownership:** owned by the `portunus` user with mode `0640`, like the database.
- **Which year:** a row's year comes from its own time in UTC: `received_at_ms` for a door event, `occurred_at_ms` for an audit entry.
- **Tables:** `access_events` and `audit_log`, with the same columns as the main tables. They are keyed by the **original** `access_event_id` and audit `id`, plus `archived_at_ms` and the job run's ID. There are no foreign keys: a file must stand on its own, and modules, doors and members are referenced by ID as text.
- **Schema:** each file carries its own `schema_migrations` table and embedded migrations, checked by the same `CheckSchema` rules as the main database (S12).
- **New years:** the job creates a year's file the first time it needs it, migrated to the current archive schema. A tool never creates one.
- **Older files:** a past year's file is upgraded the next time the job appends to it. It is refused, and the job stops, if its schema is unknown.
- **Unknown schema:** an archive file with an unknown schema fails that night's job with a `failure` entry. It does not stop the server from starting, since the server opens archive files only during the job.
- **Indexes:** minimal (the primary keys), since the server never queries the files beyond the job's own checks. Restore reads by time range, so each table also gets one time index.

### 4.3 What a run does

For each log whose threshold is set, the job moves rows older than the threshold in batches of a few hundred rows, oldest first:

1. **Read:** read the batch from the main database with a short, indexed query.
2. **Copy:** open the year's archive file, if it is not already open for this run. Insert the batch with `INSERT OR IGNORE` on the original keys and commit.
3. **Verify:** read the batch back from the archive file and compare the row count and a SHA-256 over the rows' canonical content with the copy read in step 1. The canonical content is the main table's columns only, in a fixed order with an explicit marker for NULL; it leaves out `archived_at_ms` and the run ID, so restore can verify the same way.
4. **Remove:** only if verification passed, delete exactly those rows from the main table through `db.Worker`, in a write that re-checks they are unchanged.

The two files are written in separate commits, on purpose. SQLite does not make a transaction atomic across WAL databases, and attaching would tie up the main database's only connection. So a crash between steps 2 and 4 leaves the rows in both files, and the next night's `INSERT OR IGNORE` and verify make it idempotent. **A row is never removed from the main database unless the archive file has been shown to hold an identical copy.** A batch that spans New Year is split by year. The job pauses briefly between batches so door requests are never starved, and closes every archive file when it finishes.

**Load on the main database.** Door decisions, heartbeats, audit writes and console pages all share the main database's one connection and `db.Worker` queue. A run holds that connection only for each batch's read and remove, a few milliseconds to tens of milliseconds, and never while it writes the archive file, which has its own connection. Between batches the job pauses. Batch size and pause length are tuning values set from the Phase 2 measurements.

Each run writes one `log.archive` audit entry (actor `system`) with:

- the logs and row counts moved;
- the oldest and newest timestamps moved;
- the archive files written;
- the batch hashes;
- how long the run took, and whether it completed or stopped at the time limit (`incomplete`).

A failed run writes a `failure` entry with a reason, and the rows stay in the main database. These entries are audit rows like any other and are archived in their turn.

### 4.4 Settings

The thresholds and the archive directory stay environment settings. They are deployment decisions, set with the other retention settings:

| Variable | Default | Purpose |
|---|---|---|
| `PORTUNUS_ACCESS_LOG_ARCHIVE_AFTER_DAYS` | `90` | Move door events older than this; `0` keeps them all in the main database; otherwise at least `30` |
| `PORTUNUS_AUDIT_LOG_ARCHIVE_AFTER_DAYS` | `90` | The same for audit entries |
| `PORTUNUS_LOG_ARCHIVE_DIR` | `archive/` beside the database | Where archive files are written |

`config.Validate()` refuses a threshold between 1 and 29 in every profile. In prod it also checks that the archive directory exists and is writable when either threshold is set.

**Start time, in the console (S4, S11):**

- **Storage:** the start time (UTC) is kept in a new `settings` table (key, value, `updated_at_ms`, `updated_by_uuid`) in the main database, so it survives restarts and upgrades. It is the first console-editable setting. An unset start time means `02:00`.
- **Console page:** a new Settings page at `/admin/ui/settings` shows:
  - the start time, editable;
  - the thresholds, read-only, since they come from the environment;
  - the last run's time, result and row counts;
  - how many rows are past each threshold and still waiting to move.
- **REST routes:** `GET /admin/v1/settings` and `PUT /admin/v1/settings/nightly-start-time`.
- **Permissions:** viewing requires `settings.view`, given to admin and operator. Changing requires `settings.edit`, admin only. Both are new and seeded by a migration.
- **Audit:** every change writes `settings.update` with the old and new values.

### 4.5 Restore

`portunus-server archive restore --db --archive --from --to [--table]`:

- **What it does:** copies the selected rows from a year's archive file back into the main database under their original keys, and verifies them the same way as §4.3.
- **Audit:** records a `log.restore` audit entry with actor `cli`, the OS user and host, as `admin reset-password` does.
- **The archive copy stays:** restored rows are left in the archive file too, so a restore never loses anything.
- **Restored rows are archived again:** if a restored row is still past its threshold, the next run finds its identical copy in the archive file and removes it from the main database again. Restore does not mark rows to be skipped. The admin decides how to proceed, for example by raising or turning off the threshold before restoring, and putting it back afterwards (S17).
- **Safety:** the command refuses to run while the server is running. The server holds an exclusive `flock` on a lock file beside the database for as long as it runs; the command takes the same lock and fails if it cannot. SQLite cannot reliably tell whether another process has a database open. It never creates or migrates either file (S12).

### 4.6 Space

Removing rows frees pages inside the main database file for reuse but does not shrink it. A maintenance task (`task db:compact`, server stopped) runs `VACUUM` and is documented with the backup procedure. Removing rows never renumbers `access_event_id`: it is `INTEGER PRIMARY KEY AUTOINCREMENT`, so archive keys stay stable.

### 4.7 Backups

A complete backup is the main database plus every archive file.

- **Order:** back up the main database, then the archive files, outside the nightly window. Every record then appears at least once across the set.
- **Duplicates:** a record in both copies is harmless, because archiving and restore are idempotent on the original keys.
- **Past years:** a past year's file no longer changes once that year's rows have all moved, so it needs backing up only once.

### 4.8 Integrity (later)

The IEC 62443 gap analysis lists the on-host audit log as mutable (gap G6), and archive files are no better or worse. An optional later phase can chain the runs: each `log.archive` entry would carry the previous run's hash, so tampering with an archive file is detectable. Shipping archive files to an off-host collector belongs to that gap's own work.

## 5. Phases

### Phase 0: docs cohesion pass (docs only)

Bring every project doc in line with the records-kept policy and with Admin UI v1, before the archive work changes them again.

1. **State the policy once.** Add a "Records are kept" section to `database.md`, covering:
   - what is permanent (modules and doors);
   - what is archived (members and roles; only roles can be restored today);
   - what is revoked with its row kept (door grants);
   - the one exception (heartbeats).

   `security.md`, `architecture.md`, `api.md` and `getting_started.md` link to it instead of restating it.
2. **Fix statements that are now wrong or misleading:**
   - **`database.md` foreign key behavior:** it describes deleting `member_access` and `admin_users` rows, which no code path does.
   - **`security.md` "Lapsed link":** it says grant scope closes through `ON DELETE SET NULL`, which cannot fire because members are never deleted. Describe the real check in `checkHeldScope`.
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

### Phase 1: nightly runner and the Settings page

- The `settings` table, the `settings.view` and `settings.edit` permissions, and the `settings.update` audit action, all seeded by migration.
- `NightlyJobs` with the start time, rescheduling and one-run-at-a-time. It runs no job yet.
- The Settings page and its REST routes.
- **Tests:**
  - start-time validation, plus the daylight-saving and missed-night scheduling rules (with an injected clock);
  - rescheduling without a restart;
  - each route is gated by its permission, and each change is audited with old and new values.

### Phase 2: archive files and the archive job

- The archive schema, embedded migrations and `CheckSchema` for archive files.
- The threshold settings and their `Validate()` rules.
- The §4.3 run, with its `log.archive` entries.
- The "older records are archived" notice on the live log pages and the Activity and History panels.
- Last-run and backlog figures on the Settings page and in `GET /admin/v1/health`.
- Off by default.
- **Tests:**
  - every row is moved exactly once;
  - a crash between copy and remove (simulated) loses and duplicates nothing;
  - a verification mismatch removes nothing;
  - a batch spanning New Year goes to both year files;
  - an unknown archive schema stops the run and leaves the rows in place;
  - the 30-day minimum is enforced;
  - the run stops at the time limit and records `incomplete`;
  - door-decision and heartbeat latency during a large run stays within a stated limit, measured on the Pi; if it does not, the process and schedule are reviewed before Phase 2 merges (S15);
  - the audit entries record what they should.

### Phase 3: restore and operations

- `portunus-server archive restore`.
- The server's lock file, checked by `archive restore` and by `admin reset-password` (S16).
- `task db:compact`.
- Backup, deploy-snapshot and recovery docs that include the archive directory.
- Troubleshooting entries.
- **Tests:**
  - a restore round trip leaves both copies identical;
  - restore and `reset-password` refuse while the server runs;
  - restore records its audit entry.

### Phase 4 (optional): integrity chain

Hash chain across runs (§4.8).

## 6. Deferred

- **Viewing archived records** (console or CLI). Revisit if operators need to look past the thresholds without restoring.
- **Other nightly jobs**, such as moving the heartbeat pruner onto the nightly runner.

## 7. Related work

- **Delete-path audit** (separate): find every code path that removes records (known so far: console sessions, and role permission rows on save) and turn each into a kept record, heartbeats excepted. Phase 0 documents these paths but does not change them.
- **REST list pagination** (separate): the admin REST list endpoints still return every row.
