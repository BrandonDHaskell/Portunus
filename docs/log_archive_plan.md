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
| S7 | **One archive file per calendar year** (D1). |
| S8 | **The archive keeps what it receives forever.** The archive threshold decides when a row leaves the main database; nothing ever leaves the archive. An old year's file can be copied to cold storage, but Portunus never removes rows from it. |
| S9 | **Minimum threshold: 30 days** (D3). The server refuses a lower value at startup. |
| S10 | **Archived records are browsable in the console** (D4), through **separate services, workers, connection pools and routes** from the main database, so archive work and long archive queries have as little effect as possible on the main database and on door decisions. §4.8 describes how the server runs the two databases. |
| S11 | **Restore is command line only** (D5). |

## 3. Ground rules

These carry over from the Admin UI v1 plan.

- **One phase, one PR**, each with its tests and docs. Every PR passes `fmt:server:fix`, `vet:server`, `lint:server`, `test:server:race`, `docs:check` and `ci:server:smoke`.
- **Layering:** handlers call services; services call store interfaces; only `store/sqlite` touches SQL; every write goes through `db.Worker`.
- **The access decision is untouched.** Archiving must never block or slow `AccessService.Decide`, and a failed archive run must never affect a door. Archive work runs in small batches so the single writer is never held for long.
- **Fail safe, not open:** on any doubt (a copy that does not verify, an archive file that will not open, an unknown schema) a run stops and leaves the rows in the main database.
- **Every route is permission-gated and every mutation audited.**

## 4. Design

### 4.1 The archive file

- One SQLite file per calendar year (S7), named `portunus-archive-YYYY.db`, under `PORTUNUS_LOG_ARCHIVE_DIR` (default: an `archive/` directory beside the main database), owned by the `portunus` user with mode `0640`, like the database. A row's year comes from its own time in UTC: `received_at_ms` for an access event, `occurred_at_ms` for an audit entry.
- It holds `access_events` and `audit_log` tables with the same columns as the main tables, keyed by the **original** `access_event_id` and audit `id`, plus `archived_at_ms` and the archive run's ID. It has no foreign keys: it must stand on its own, and modules, doors and members are referenced by ID as text.
- It carries its own `schema_migrations` table and its own embedded migrations, checked with the same `CheckSchema` rules as the main database (S5).
- Indexes match the reads in §4.4: `received_at_ms` for access events; `(occurred_at_ms, id)` and the filter indexes for audit entries.

### 4.2 The archive run

A background `LogArchiver`, shaped like `HeartbeatPruner`, runs at startup and then every `PORTUNUS_LOG_ARCHIVE_INTERVAL_HOURS`. Each run moves rows older than `PORTUNUS_LOG_ARCHIVE_AFTER_DAYS` in batches of a few hundred rows:

1. **Read:** read the batch from the main database with a short, indexed query.
2. **Copy:** write the batch into the year's archive file through the archive's own writer (§4.8), with `INSERT OR IGNORE` on the original key, then commit.
3. **Verify:** read the batch back from the archive and compare the row count and a SHA-256 over the rows' canonical content with the copy read in step 1.
4. **Remove:** only if verification passed, delete exactly those rows from the main table through the main `db.Worker`, in a write that re-checks they are unchanged.

The steps are separate commits in separate files on purpose. The archive is never `ATTACH`ed to the main connection: that would tie the main database's only connection up for the length of the copy, and SQLite does not make a transaction atomic across attached WAL databases anyway. A crash after step 2 leaves the rows in both files; the next run's `INSERT OR IGNORE` and verify make it idempotent. A row is never removed from the main database unless the archive has been shown to hold an identical copy. A batch whose rows span a year boundary is split by year.

Each run writes one `log.archive` audit entry (actor `system`) with:

- the tables;
- the row counts;
- the oldest and newest timestamps moved;
- the archive file name;
- the batch hashes.

A failed run writes a `failure` entry with a reason. These entries are audit rows like any other and are archived in their turn, years later.

**Open decision D2:** whether the access log and the audit log share one threshold or each has its own (for example access events move after 90 days, audit entries after 365). Recommendation: one each, since audit entries are few and often wanted live for longer. Either way the minimum is 30 days (S9), and the archive keeps everything it receives (S8).

### 4.3 Configuration

| Variable | Default | Purpose |
|---|---|---|
| `PORTUNUS_LOG_ARCHIVE_AFTER_DAYS` (or one per log, D2) | `0` | Move rows older than this to the archive; `0` keeps everything in the main database; otherwise at least `30` |
| `PORTUNUS_LOG_ARCHIVE_DIR` | `archive/` beside the database | Where archive files live |
| `PORTUNUS_LOG_ARCHIVE_INTERVAL_HOURS` | `24` | How often the archiver runs |

| `PORTUNUS_LOG_ARCHIVE_QUERY_TIMEOUT_SECONDS` | `30` | Longest an archive read may run before it is cancelled |
| `PORTUNUS_LOG_ARCHIVE_MAX_QUERIES` | `2` | Archive reads allowed at once; more wait or are refused |

`config.Validate()` refuses a threshold between 1 and 29 in every profile. In prod it also checks that the archive directory exists and is writable when archiving is on.

### 4.4 Reading archived records

- **Log pages and panels:** the access log, the audit log and the Activity and History panels read the main database. When their filters reach back past the archive threshold, they say that older records are archived and link to the archive view.
- **Archive view** (S10): read-only console pages under `/admin/ui/archive/...`, and REST routes under `/admin/v1/archive/...`, for archived access events and audit entries. They have the same filters and keyset paging as the live pages, add a year selector, and are gated by the existing `access_log.list` and `audit_log.list` permissions. They are served by an `ArchiveReadService` with its own store and connection pool (§4.8); no archive route touches the main database's connection.
- **Names in archived rows:** archived rows carry IDs. The view resolves door, module, member-label and username names with one short batched read of the main database per page, the same lookup the live pages use. If that read fails, the page still renders, showing IDs.
- **Dashboard:** its counts cover recent windows only, so it is unaffected.

### 4.5 Restore

Restore is command line only (S11). `portunus-server archive restore --db --archive --from --to [--table]` copies the selected rows back into the main database under their original keys, verifies them the same way, and records a `log.restore` audit entry with actor `cli`, the OS user and host, as `admin reset-password` does. Restored rows are left in the archive too, so a restore never loses anything. A later run sees they are already archived and does not copy them again.

The restore command refuses to run while the server holds the database. It never creates or migrates either file (S5).

### 4.6 Space

Deleting rows frees pages inside the SQLite file for reuse but does not shrink the file. The plan adds a maintenance task (`task db:compact`, server stopped) that runs `VACUUM`, documented with the backup procedure. Removing rows never renumbers `access_event_id`: it is `INTEGER PRIMARY KEY AUTOINCREMENT`, so the archive keys stay stable.

### 4.7 Integrity (later)

The IEC 62443 gap analysis lists the on-host audit log as mutable (gap G6). Archive files make that no better and no worse. An optional later phase can add a hash chain across archive runs (each run's `log.archive` entry includes the previous run's hash), so tampering with an archive file is detectable. Shipping archive files to an off-host collector belongs to that gap's own work.

### 4.8 Running two databases

The main database stays the server's only critical dependency. Everything about the archive is isolated from it, so archive work and slow archive queries cannot hold up a door decision, and a broken archive cannot stop the server.

**Why isolation matters here.** The main database is opened with a single connection (`SetMaxOpenConns(1)` in `db/open.go`), and every write is serialized through one `db.Worker`. Any long statement on that connection, read or write, makes every other request wait behind it, `AccessService.Decide` included. So the rule is: **nothing archive-related runs a long statement on the main connection.** The archiver touches the main database only in short, indexed, batched statements, and archive reads never touch it except for the per-page name lookup.

**Components.** Each is constructed in `main.go`, kept apart from the main ones:

| Component | Database | Role |
|---|---|---|
| `db.Worker` (existing) | main | All main writes, including the archiver's remove step |
| `archive.Manager` (new) | archive files | Opens, checks and caches the per-year files; owns their connections |
| archive writer (new, one per year file, from the manager) | archive file | Serializes the archiver's copy writes to that file; never shared with request handlers |
| archive read pool (new) | archive files, `mode=ro` | Serves archive views; bounded by `PORTUNUS_LOG_ARCHIVE_MAX_QUERIES`; every query carries `PORTUNUS_LOG_ARCHIVE_QUERY_TIMEOUT_SECONDS` |
| `LogArchiver` (new worker) | both | The run in §4.2, in its own goroutine, with its own context |
| `ArchiveReadService` (new) | archive (plus main for names) | The archive view's service; separate from `AccessLogService` and `AuditLogService` |

**File handling.**
- The manager opens the current year's file read-write, for the archiver only. Earlier years are opened read-only when a view asks for them, kept in a small cache, and closed when idle.
- Each file has its own WAL, `busy_timeout` and schema check (S5). The connection settings match the main database's, except that read pools are `mode=ro` with `query_only`.
- A new year's file is created by the server, never by a tool, the first time the archiver needs it. It is migrated to the current archive schema like the main database, and recorded in the run's audit entry.
- Older year files are upgraded when the server first opens them read-write. A file the server cannot upgrade is opened read-only and reported. A file with a schema the server does not know is refused (S5).

**Startup and failure.**
- The main database opens and passes its schema check first, exactly as today. The archive comes up after it and never blocks it.
- If the archive directory or a file cannot be opened or checked, the server **still starts**. The archiver stays stopped, the archive views say the archive is unavailable, the health endpoint reports why, and a `log.archive` failure entry is written. Rows simply stay in the main database until the problem is fixed, so nothing is lost and no door is affected.
- If an archive query times out or the read pool is full, that one page reports it. Main pages are unaffected.

**Health and shutdown.**
- `GET /admin/v1/health` gains an archive section:
  - whether archiving is on;
  - the last run's time, result and row counts;
  - how many rows are past the threshold and still waiting to move;
  - the open files, and any refused ones.
- On shutdown, the archiver finishes or abandons its current batch first (an abandoned batch is safe, §4.2). The archive connections then close before the main database's.

**Backups.** A consistent backup is the main database plus every archive file. Since rows move from main to archive, the documented order is: stop the archiver (or the server), back up the main database, then the archive files. A row then appears at least once across the set, never zero times. A copy that appears in both is harmless, because restore and archiving are idempotent on the original keys.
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

- Archive schema, embedded migrations, open and `CheckSchema` for the archive files.
- `archive.Manager`: per-year files, the read-only cache, the archive writers, the bounded read pool with timeouts.
- Startup that survives a broken archive, and the archive section of the health endpoint.
- Configuration and `Validate()` rules.
- Nothing moves yet.
- **Tests:**
  - the schema applies;
  - an unknown archive schema is refused;
  - an unreadable or refused archive leaves the server running and reports it;
  - the read pool's limit and timeout are enforced;
  - the configuration is validated, including the 30-day minimum.

### Phase 2: the archiver

- `LogArchiver` with copy, verify and remove, batched through `db.Worker`, with `log.archive` audit entries.
- Off by default.
- **Tests:**
  - every row is moved exactly once;
  - a crash between copy and remove (simulated) loses and duplicates nothing;
  - a verification mismatch removes nothing;
  - `Decide` latency is unaffected under a long run and under slow archive reads (race and timing tests);
  - a batch spanning New Year goes to both year files;
  - the audit entries record what they should.

### Phase 3: reading the archive

- `ArchiveReadService`, the console archive pages and the `/admin/v1/archive/...` REST routes, and the archive notice on the live log pages and panels.
- **Tests:**
  - paging through archived rows returns each row once, within and across year files;
  - no archive route uses the main database's connection beyond the name lookup;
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

## 7. Decisions

| # | Question | Decision |
|---|---|---|
| D1 | One archive file per year, or one file | One per year (S7) |
| D2 | One threshold for both logs, or one per log | **Open**: recommendation one per log (§4.2) |
| D3 | Minimum threshold | 30 days, refused below at startup (S9) |
| D4 | Console archive view or CLI only | Console, through separate services, pools and routes (S10, §4.8) |
| D5 | Restore from the CLI or the console | CLI only (S11) |
