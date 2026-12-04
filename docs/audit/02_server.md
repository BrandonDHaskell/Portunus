
# Audit 02: Server

Status: draft for review, 2026-12-03. Branch `docs/system-audit`, base `main` at `59e2691`.

State after the credential model reset, and the phase that fixes each finding: [remediation plan](remediation_plan.md#finding-tracker).

This audit covers the Go server in `server/`: how it is built and configured, how each
admin route is authorized, how sessions and accounts work, the device-facing seam
(HTTP and gRPC into one service layer), and its behavior under race, fuzz and
live-binary tests. Database findings are in [Audit 01](01_database.md) and are only
cross-referenced here. Wire-level gRPC detail (contract, codegen, deadlines, network
faults) is left for Audit 04. Rules extracted here are added to
[business_rules.md](business_rules.md).

Severity scale as in Audit 01: **critical** (a door can open for someone who should be
denied, or audit can be silently lost at scale), **high** (a stated rule is not
enforced, with a real window), **medium** (integrity, traceability or availability gap
needing a fix), **low** (hardening or hygiene), **info** (observation, no action
required).

## Contents

- [Method and evidence](#method-and-evidence)
- [Findings summary](#findings-summary)
- [1. Toolchain and static analysis](#1-toolchain-and-static-analysis)
- [2. Configuration and startup](#2-configuration-and-startup)
- [3. Route authorization (RBAC)](#3-route-authorization-rbac)
- [4. Accounts, sign-in and sessions](#4-accounts-sign-in-and-sessions)
- [5. Device seam: HTTP and gRPC](#5-device-seam-http-and-grpc)
- [6. Layering and audit robustness](#6-layering-and-audit-robustness)
- [7. Deployment on epiphany](#7-deployment-on-epiphany)
- [Docs drift](#docs-drift)
- [Not done in this pass](#not-done-in-this-pass)

## Method and evidence

| Step | What was run | Result |
|------|--------------|--------|
| Known vulnerabilities | `task vuln:server` (govulncheck v1.10.0) with local Go 1.27.1 | 12 standard-library vulnerabilities reachable from server code, 0 in modules; see [SRV-TOOL-01](#srv-tool-01-medium-reachable-standard-library-vulnerabilities-build-toolchain-not-pinned) |
| Lint and gosec | `task lint:server` (golangci-lint v2.15.0: errcheck, govet, ineffassign, staticcheck, unused, gosec) | 0 issues |
| Vet | `task vet:server` | Clean |
| staticcheck, every check | `staticcheck -checks all ./...` (2026.2.2) | Style only: ST1000 (package comments) and two ST1020 (`device_store.go:23,66`) |
| Lint suppressions | `grep nolint\|nosec` outside tests | 17, each reviewed; all justified (G202 on fixed-fragment SQL, G203 on escaped HTML, G101 on reason codes, G124 on TLS-dependent `Secure`) |
| Composition root and config | Read `cmd/portunus-server/main.go`, `internal/config/config.go` | Section 2 |
| Route map | Every `mux.HandleFunc` in `internal/httpapi`, with its guard; compared with `routes_test.go` | 27 REST and 50 UI routes behind a permission guard (all 77 in `routes_test.go`), 6 session-only, 5 open plus 3 device routes; section 3 |
| Service rules | Read auth, admin-user, password-reset, role, door-authorization, provisioning, heartbeat, expiry and audit services | Sections 3 to 6 |
| Behavior probes | Throwaway tests in `internal/httpapi` and `internal/replay` (deleted after the run) using the existing full-server harness | **S1** to **S7** below |
| Live binary | `task build:server`, then the binary started with seven config sets, including a full `prod` boot on 127.0.0.1 with a throwaway self-signed cert and random secrets; probed with `curl` and `grpcurl` | **L1** to **L4** below |
| Race suite | `task test:server:race` | All 10 test packages pass (`httpapi` 257 s, `service` 120 s, `store/sqlite` 40 s, `cmd/portunus-server` 10 s) |
| Fuzzing | `FUZZTIME=3m task fuzz:server` (four targets: credential UID parser, gRPC HMAC projection, replay store, HTTP device endpoints) | No crashers in 3 min per target: credential UID parser 31.7 M execs, HMAC projection 18.8 M, replay store 224.6 M, device endpoints 3.9 M. The replay fuzzer did not catch S1 because it asserts no crash, not the nonce-lifetime property |

Probe and live results cited below:

| ID | What | Result |
|----|------|--------|
| S1 | Replay store, device clock 30 s ahead: same nonce at first sight, +30 s, +61 s | Accepted, rejected (`nonce already seen`), **accepted** |
| S2 | Unsigned POST to `/admin/../v1/heartbeat` and variants with HMAC on | 307 to `/v1/heartbeat` (where HMAC applies) or 404; no heartbeat stored. Not a bypass |
| S3 | Two admins each set an expiry two days out on the other | Both accepted; both accounts lapse on the same day, leaving no admin |
| S4 | 30 parallel failed logins from one host | 30 × 401, 0 × 429: every attempt reached bcrypt |
| S5 | The same signed HTTP heartbeat sent three times | 200 each time |
| S6 | Content type of admin REST bodies | `POST /admin/v1/login` with `Content-Type: text/plain` and a JSON body is processed (401 on a wrong password, not 415) |
| S7 | Audit rows after a successful and a failed console login | None (harness and live binary) |
| L1 | `PORTUNUS_ENV=dev`; `prod` with nothing set; bad integer | Refused with a message naming each problem |
| L2 | `prod`, HMAC secret and credential-hash secret both `x`, cert path missing | Passes validation, migrates the DB, starts the expiry worker, bootstraps `admin` and writes the password file, **then** exits on the missing cert |
| L3 | Full `prod` boot | HSTS and CSP on UI pages; cookie `HttpOnly; Secure; SameSite=Strict; Path=/admin/`; TLS 1.1 refused; gRPC reflection off; unsigned and badly signed HTTP and gRPC device calls rejected (`missing_signature`, `Unauthenticated`); DB and password file mode 0600 |
| L4 | `ci` with `PORTUNUS_ALLOW_ALL=true`, no HMAC secret, no hash secret | Starts, with TLS, allow-all and HMAC off |

Tool versions: Go 1.27.1 linux/amd64 locally (`server/go.mod` says `go 1.26.0`, no
`toolchain` line), golangci-lint v2.15.0, staticcheck 2026.2.2, govulncheck v1.10.0,
grpcurl from `~/go/bin`.

## Findings summary

| ID | Severity | Finding |
|----|----------|---------|
| [SRV-DEV-01](#srv-dev-01-high-no-per-module-identity) | high | One HMAC secret is shared by every module: any module, or anyone holding one module's NVS, can speak as any other module, including a PEU |
| [SRV-TOOL-01](#srv-tool-01-medium-reachable-standard-library-vulnerabilities-build-toolchain-not-pinned) | medium | 12 reachable standard-library vulnerabilities in the Go used for local and deploy builds; nothing pins the build toolchain |
| [SRV-DEV-02](#srv-dev-02-medium-replay-store-forgets-nonces-too-early) | medium | The replay store forgets a nonce before its timestamp leaves the window: a request from a module whose clock runs ahead can be replayed |
| [SRV-AUTH-01](#srv-auth-01-medium-sign-ins-are-not-audited) | medium | Console sign-ins, failed sign-ins, lockouts and the first-run admin account are not written to the audit log |
| [SRV-AUTH-02](#srv-auth-02-medium-login-limiter-bypassed-by-parallel-requests) | medium | The login limiter checks before and counts after bcrypt, so parallel attempts bypass the 5-per-minute limit |
| [SRV-RBAC-01](#srv-rbac-01-medium-last-admin-protection-ignores-future-expiries) | medium | Last-admin protection ignores future expiries: admins can expire each other until none remain |
| [SRV-ARCH-01](#srv-arch-01-medium-admin-audit-entries-can-be-lost-silently) | medium | Admin audit entries are written after the change, outside its transaction, and a failed write is dropped without any signal |
| [SRV-CFG-01](#srv-cfg-01-medium-startup-changes-the-database-before-all-fatal-checks) | medium | Startup changes the database (migrate, expiry sweep, admin bootstrap) before every fatal configuration check has run |
| [SRV-RBAC-02](#srv-rbac-02-low-coarse-permissions) | low | Coarse permissions: `admin_user.edit` includes password reset, so an account can take over any peer with the same permissions; `member.disable` also enables |
| [SRV-RBAC-03](#srv-rbac-03-low-held-scope-grant-rules) | low | Held-scope grants can outlast the grantor's own access and can revoke anyone's grant on that door |
| [SRV-AUTH-03](#srv-auth-03-low-csrf-defence-is-samesitestrict-only) | low | CSRF protection rests on `SameSite=Strict` alone; REST accepts any content type |
| [SRV-DEV-03](#srv-dev-03-low-heartbeats-can-be-replayed) | low | Heartbeats have no replay protection: a captured heartbeat keeps a dead or unplugged module looking healthy |
| [SRV-DEV-04](#srv-dev-04-low-the-transports-authenticate-different-fields) | low | The two transports authenticate different things: HTTP signs the whole body, gRPC signs a projection that leaves heartbeat health fields and `door_closed` unsigned |
| [SRV-CFG-02](#srv-cfg-02-low-validation-checks-presence-not-quality-ci-is-unguarded) | low | `prod` validation checks only that secrets are present; `ci` allows allow-all and no HMAC on any network |
| [SRV-CFG-03](#srv-cfg-03-low-missing-timeouts-and-limits) | low | No read, write or idle timeouts on HTTP; no connection or stream limits on gRPC |
| [SRV-RBAC-04](#srv-rbac-04-low-health-endpoint-is-session-only) | low | `/admin/v1/health` needs only a session, not a permission or a changed password, and shows peer IPs of failed device calls |
| [SRV-ARCH-02](#srv-arch-02-low-credential-hashing-in-the-http-layer) | low | Credential hashing for admin attach happens in the HTTP layer; the hash secret is injected into two layers separately |
| [SRV-ARCH-03](#srv-arch-03-low-refused-privileged-actions-are-audited-inconsistently) | low | Refused privileged actions are audited inconsistently; 403s at the route guard are never audited |
| [SRV-DEV-05](#srv-dev-05-low-device-auth-monitor-churn) | low | Unauthenticated callers can churn the 256-entry device-auth-failure monitor and write one log line per request |
| [SRV-DEP-01](#srv-dep-01-medium-the-deployed-server-carries-the-standard-library-vulnerabilities) | medium | The binary running on epiphany is built with Go 1.27.1 and has the 12 reachable standard-library vulnerabilities |
| [SRV-DEP-02](#srv-dep-02-low-the-systemd-sandbox-is-minimal) | low | The systemd unit has a minimal sandbox (`systemd-analyze security` 8.3, "EXPOSED") and no memory limit |
| [SRV-DEP-03](#srv-dep-03-low-the-first-run-password-file-is-still-on-disk) | low | The first-run admin password file is still on disk 12 hours after the database was recreated |
| [SRV-DEP-04](#srv-dep-04-info-deployed-state) | info | Deployed state: commit `bdf4875`, one migration behind `main`; database recreated on 2026-12-02 |
| [SRV-CFG-04](#srv-cfg-04-info-one-listener-for-console-and-devices) | info | Admin UI, admin REST and HTTP device endpoints share one listener, so the console cannot be firewalled apart from module traffic |
| [SRV-TOOL-02](#srv-tool-02-info-positive-controls) | info | Positive controls confirmed: lint, gosec, vet and staticcheck clean; route permission matrix is tested and complete; prod refuses unsafe boots; HMAC cannot be bypassed by path tricks |

---

## 1. Toolchain and static analysis

#### SRV-TOOL-01 (medium): Reachable standard-library vulnerabilities; build toolchain not pinned

govulncheck finds 12 vulnerabilities in Go 1.27.1's standard library with call paths
from server code. Every one is fixed by 1.27.4:

| ID | Package | Fixed in | Reached from |
|----|---------|----------|--------------|
| GO-2026-6859 | net/http | 1.27.4 | HTTP listener |
| GO-2026-6809 | crypto/x509 | 1.27.3 | TLS cert load and handshake |
| GO-2026-6617, 6612, 6611, 6603 | net/http/internal/http2 | 1.27.2 | HTTP/2 (admin UI over TLS) |
| GO-2026-6613, 6609 | net/http | 1.27.2 | HTTP listener |
| GO-2026-6608 | net/textproto | 1.27.2 | header parsing |
| GO-2026-6607 | crypto/tls | 1.27.2 | both TLS listeners |
| GO-2026-6600, 6599 | html/template | 1.27.2 | admin UI rendering (`ui.go:150`) |

`server/go.mod` declares `go 1.26.0` and no `toolchain`, so a binary is built with
whatever Go the builder has. CI's server job installs `go-version: stable`
(`.github/workflows/ci.yml:37`), so its govulncheck can pass while a binary built and
deployed from a workstation (`task build:server:arm64`, `task deploy:server`) carries
these. The deployed binary on epiphany was not checked in this pass.

Recommendation: update local Go to 1.27.4 or later and rebuild/redeploy; add a
`toolchain go1.27.4` line (or newer) to `go.mod` so every build uses a patched release;
have `deploy:server` run `vuln:server` first.

#### SRV-TOOL-02 (info): Positive controls

- `task lint:server` (gosec included), `task vet:server` and staticcheck are clean.
  The 17 suppressions are narrow and commented.
- Every admin route is guarded, and the guard table in
  `internal/httpapi/routes_test.go` is checked against the registered routes
  (`TestRoutePermissionMatrix_CoversEveryAdminRoute`), with allow/deny tests per
  route for REST and UI.
- `prod` refuses to start without TLS, HMAC and a credential-hash secret, and with
  allow-all (L1, L3). gRPC reflection is off in prod (L3).
- An unsigned device request cannot reach a device handler by starting its path
  with `/admin/` (S2): `ServeMux` redirects a non-canonical path to the canonical one,
  where the HMAC middleware applies.
- Login takes the same bcrypt time for unknown, disabled and expired accounts
  (`auth_service.go:160-189`), and the lockout is keyed on the peer address, not the
  username, and ignores `X-Forwarded-For`.

## 2. Configuration and startup

### 2.1 Profiles and what they enforce

| | `local` (default) | `ci` | `prod` |
|---|---|---|---|
| Validation (`config.go:96`) | none | gRPC listener required | TLS files, HMAC secret, hash secret required; allow-all forbidden |
| TLS | off unless files given | ephemeral self-signed if no files | files required |
| HMAC on device calls | only if secret set | only if secret set | always |
| Allow-all | allowed | allowed | refused |
| Unkeyed credential hash | with escape hatch | with escape hatch | impossible (secret required) |
| Dev seed | yes | no | no |
| gRPC reflection | on | on | off |

Unset or empty integer variables take defaults; a set but unparsable one is an error,
and every bad variable is reported at once (`config.go:126-162`, L1). Intervals of 0
fall back to defaults in the workers (`expiry_worker.go:51`, `heartbeat_pruner.go:38`).

### 2.2 Startup order (`main.go`)

1. Parse and validate config (39-47).
2. Open, migrate, and in `local` seed the DB (53-63).
3. Start the heartbeat pruner (90).
4. Fail if there is no credential-hash secret and no escape hatch (98-106).
5. Wire the access service and fail if it is mis-wired (`Validate`, 118).
6. Start the expiry worker, which sweeps immediately (128).
7. Bootstrap the first admin and write its password file (141-146).
8. Start the session sweeper (153).
9. Load the TLS certificate, fatal on error (196-200).
10. Start HTTP, then gRPC listeners in goroutines.

#### SRV-CFG-01 (medium): Startup changes the database before all fatal checks

Steps 2, 3, 6 and 7 write to the database before steps 4, 5 and 9 can stop startup
(L2). `logger.Fatalf` exits without running the deferred `Stop`/`Close` calls, so an
in-flight sweep or worker write is cut off. Two consequences:

- A mistyped `PORTUNUS_DB_PATH` with a bad cert path creates a new database, a new
  `admin` account and a new password file next to it before failing.
- Under systemd `Restart=`, a misconfigured server sweeps member expiry and
  archiving on every restart while never serving.

Recommendation: do every check that can fail (config, secrets, TLS load, wiring) before
`db.Open`; start background workers only after both listeners are bound.

#### SRV-CFG-02 (low): Validation checks presence, not quality; `ci` is unguarded

L2 started with both secrets set to `x`. Hazard #11 documents this; the code still
does not enforce length or that the two secrets differ. Separately, the `ci` profile
accepts allow-all with no HMAC (L4) and binds wherever `PORTUNUS_HTTP_ADDR` says;
started by mistake on the LAN, it opens every door to every card.

Recommendation: in `prod`, require each secret to be at least 32 bytes and the two to
differ. In `ci`, refuse allow-all unless the listeners are on loopback.

#### SRV-CFG-03 (low): Missing timeouts and limits

`http.Server` sets only `ReadHeaderTimeout: 5s` (`server.go:262`). A client that sends
headers and then trickles a body holds a goroutine indefinitely (device bodies are
capped at 4 KiB and admin bodies at 16 KiB, but not in time). The gRPC server sets
keepalive but no `MaxConcurrentStreams`, connection limit or `MaxRecvMsgSize` (default
4 MiB against 4 KiB on HTTP).

Recommendation: set `ReadTimeout`, `WriteTimeout` and `IdleTimeout` (for example 15 s,
30 s, 120 s); set `grpc.MaxRecvMsgSize(4096)` and `MaxConcurrentStreams`.

#### SRV-CFG-04 (info): One listener for console and devices

`/admin/*` and `/v1/*` are served on `PORTUNUS_HTTP_ADDR`. If current firmware is
gRPC-only, as `CLAUDE.md` states (Audit 03 checks this), the HTTP device routes are
unused in production, but the admin console is
reachable from whatever network the modules are on. A separate admin address (or
disabling the HTTP device routes in prod) would let the console be firewalled.

## 3. Route authorization (RBAC)

### 3.1 Guards

Every admin route uses one of five guards (`session.go`, `middleware.go`, `ui.go`):

| Guard | Session | `must_change_pw` blocked | Permission |
|-------|---------|--------------------------|------------|
| `requirePermission` / `requireUIPermission` | yes | yes | one |
| `requireEitherPermission` / `requireUIEitherPermission` | yes | yes | either of two (`_held` or `_any`; the service checks scope) |
| `requireAllPermissions` / `requireUIAllPermissions` | yes | yes | all listed (module replace) |
| `requireSession` / `requireUISession` | yes | no | none (logout, change password, `/admin/v1/health`) |
| none | no | no | login pages, static assets; `GET /admin/ui/` checks session and `must_change_pw` itself and shows tiles per permission |

The session is resolved on every request (`auth_service.go:230`): expired session,
disabled or expired account, or no role all mean no session. Permissions are re-read
from the role each request, so a role or account change takes effect on the next
request without ending sessions.

### 3.2 Route to permission

REST (`server.go:107-200`) and UI (`ui_*.go`) differ in coverage: console accounts and
roles are managed only in the UI; member edit and enable exist only in the UI;
`approve` exists only in REST.

| Area | Permission | REST | UI |
|------|-----------|------|----|
| Modules | `module.list` / `module.get` | list / get | list / detail |
| | `module.register` | commission | commission |
| | `module.edit` | details | details |
| | `module.revoke` | revoke | revoke |
| | `module.register` + `module.revoke` | replace | replace (form and submit) |
| Doors | `door.list` | list, get | list, detail |
| | `door.register` | create | new, create |
| | `door.retire` | retire | retire |
| Members | `member.list` | list, pending | list, pending |
| | `member.view` | get | detail |
| | `member.enroll` | create, attach card, approve | new, create, attach card |
| | `member.edit` | | edit (label, policy) |
| | `member.disable` | disable | disable **and enable** |
| | `member.archive` / `.reactivate` / `.restore` / `.activate` | one each | one each |
| Grants | `door_auth.list` | by door, by member | (shown on detail pages) |
| | `door_auth.grant_held` or `_any` | grant | grant (member page, door page) |
| | `door_auth.revoke_held` or `_any` | revoke (DELETE) | revoke (member page, door page) |
| Accounts | `admin_user.list` | | list, **edit page** |
| | `admin_user.create` | | new, create |
| | `admin_user.edit` | | role, expiry, member link, **password reset** |
| | `admin_user.disable` | | disable, enable |
| Roles | `role.list` / `role.create` / `role.edit` / `role.assign_permissions` / `role.archive` | | list+edit page / new+create / update / permissions / archive+restore |
| Logs | `access_log.list` / `audit_log.list` | access events / audit | access events / audit |

### 3.3 Rules enforced in the services

- **Subset rule (F-7):** creating an account or assigning a role requires the role's
  permissions to be a subset of the caller's (`admin_user_service.go:94,210`); a role's
  permissions can only be set to a subset of the caller's (`role_service.go:296`).
- **Outranks rule:** role change, enable/disable, expiry, member link and password
  reset are refused when the target's role holds a permission the caller lacks
  (`loadTargetWithinCaller`, `admin_user_service.go:310`).
- **Self rules:** no self-disable (155), no self member link (282), no self password
  reset (`admin_user_reset.go:29`; use change password).
- **Last admin:** disabling, demoting or putting any expiry on the last enabled,
  unexpired `admin` is refused (164, 222, 252). See SRV-RBAC-01 and DB-BL-03.
- **Held scope:** a `_held` caller must have a linked member that is active or
  pending, enabled, and holds an active grant on the door (`door_authorization_service.go:212`).

#### SRV-RBAC-01 (medium): Last-admin protection ignores future expiries

`SetExpiry` refuses an expiry only when the target is the last qualifying admin
*now* (`admin_user_service.go:250-259`). Two admins can each give the other a future
expiry, and both lapse (S3). Combined with an expiry on oneself (allowed: there is no
self-expiry rule), a single admin can also schedule its own lapse while another admin
already has one. After the date, only the host CLI (`portunus-server admin
reset-password --enable`) can recover.

Recommendation: count admins as of the latest expiry being set (an admin counts only
if its expiry is unset or later than the new one), and run the count inside the write
transaction (DB-BL-03).

#### SRV-RBAC-02 (low): Coarse permissions

- `admin_user.edit` covers role, expiry, member link and **password reset**
  (`ui_users.go:351`). Reset returns a fresh password for the target, so a holder can
  take over any account whose permissions are a subset of its own, including another
  `admin`. The reset is audited and ends the target's sessions, so it is visible.
- `admin_user.list` gates the account edit page (`ui_users.go:339`), so viewers of the
  list see the edit forms (submits are still guarded).
- `member.disable` gates enable too (`ui_members.go:410`).
- `member.enroll` gates create, attach card and approve.

Recommendation: a separate `admin_user.reset_password` permission, seeded to `admin`
only; consider whether `admin` may reset another `admin` at all, or only via the CLI.

#### SRV-RBAC-03 (low): Held-scope grant rules

With `door_auth.grant_held`, the caller's linked member must hold the door now, but:

- the new grant's expiry is not bounded by the caller's own grant (no expiry is
  allowed while the caller's grant ends tomorrow);
- grants made this way stay after the caller loses the door or the account;
- `revoke_held` can revoke any member's grant on that door, including an `_any`
  admin's own member.

These may be intended. They are listed as open question Q12.

#### SRV-RBAC-04 (low): Health endpoint is session-only

`GET /admin/v1/health` (`server.go:118`) is behind `requireSession` only: any account,
including one that must still change its password and one with no permissions beyond
a role, sees the audit-failure counter and the device-auth-failure list with the peer
IP and claimed module ID of each failing caller (`admin.go:246`).

Recommendation: guard it with `module.list` (or a new `system.health`) and the
`must_change_pw` check.

## 4. Accounts, sign-in and sessions

- First start with an empty `admin_users` table creates `admin` with the `admin` role
  and a random 32-hex-character password, written to `initial-admin-password.txt`
  beside the DB at mode 0600 (`auth_service.go:100-157`, L3). If the file cannot be
  written, the password goes to the log.
- Passwords are bcrypt cost 12, 12 to 72 bytes (`auth_service.go:300-305`,
  `admin_user_service.go:70-75`). New and reset accounts must change the password
  before anything else.
- Sessions: 32 random bytes, hex, 8 hours fixed (not sliding). Ended by logout,
  password change, password reset (all of the target's), expiry (checked per request
  and swept hourly). Disabling an account or changing its role does not end sessions
  but takes effect on the next request through `ResolveSession`.
- Lockout: 5 failures from one peer host in 60 s returns 429 on both login routes
  (`auth.go:28`, `ui_auth.go:47`); a success clears the host's count.

#### SRV-AUTH-01 (medium): Sign-ins are not audited

`AuthService.Login` (`auth_service.go:160`) writes no audit entry on success or
failure, and neither login handler does; lockouts (429) are not recorded either. The
bootstrap `admin` account is created without an audit entry (124). S7 found no audit
row after one successful and one failed login, in the harness and in the live binary.
Logout is audited (216), so the audit log shows sessions ending but never starting.

Impact: there is no record of who signed in, from where, or of password guessing,
which also leaves `last_login_at_ms` as the only trace.

Recommendation: audit `admin_user.login` (success, with session start) and
`admin_user.login_failed` (with reason category and peer address, without the
username when the account does not exist, or with it, as you prefer), and audit the
bootstrap as a `system` actor.

#### SRV-AUTH-02 (medium): Login limiter bypassed by parallel requests

The handler calls `Allow` (`auth.go:28`), then bcrypt in `Login`, then
`RecordFailure` (`auth.go:36`). Requests in flight at the same time all pass `Allow`
before any failure is recorded. S4: 30 parallel failed logins from one host all got
401 (password checked), none 429. Guessing speed is then bounded by bcrypt cost 12
and the host's CPU cores, not by the stated 5 per minute.

Recommendation: count an attempt before the bcrypt compare (reserve a slot in
`Allow`, release it on success), or allow one in-flight login per host.

#### SRV-AUTH-03 (low): CSRF defence is `SameSite=Strict` only

There is no CSRF token, no `Origin` or `Sec-Fetch-Site` check, and REST handlers
decode JSON whatever the content type (S6), so a `text/plain` form post is a valid
REST call. `SameSite=Strict` blocks cross-site requests, but "site" is the
registrable domain or the bare IP, so another web service on the same host or IP at a
different port is same-site and its pages can send the console cookie with a POST.

Recommendation: wrap the handler in Go's `http.CrossOriginProtection` (Go 1.25+), and
require `Content-Type: application/json` on REST bodies.

## 5. Device seam: HTTP and gRPC

### 5.1 What is the same on both transports

Both decode into the same `types.*` request and call the same service method
(`HeartbeatService.Record`, `AccessService.Decide`, `ProvisionService.Provision`); no
business logic is in either handler. Both use the same HMAC secret, one shared replay
store (`main.go:159-162`), one device-auth monitor, and build the response signature
with `devicesig.AccessResponseSig`. With HMAC on, access and provision requests need a
nonce and an RFC 3339 `requested_at` within ±60 s.

### 5.2 Where they differ

| | HTTP `/v1/*` | gRPC `PortunusService` |
|---|---|---|
| Signed bytes | Whole request body (`middleware.go:75`) | Projection of chosen fields (`interceptors.go:44`) |
| Heartbeat fields signed | All | `module_id`, `sequence` only |
| Access fields signed | All | All except `door_closed` |
| Body/message size | 4 KiB | 4 MiB (gRPC default) |
| Unknown module, access | 403 with signed denial | OK with `known=false`, signed |
| Unknown module, provision | 403 JSON error | `NotFound` |
| Encodings | protobuf or JSON | protobuf |

#### SRV-DEV-01 (high): No per-module identity

Every module and the server share `PORTUNUS_HMAC_SECRET`; neither TLS listener asks
for a client certificate (`main.go:279`, `server.go:298`). A module's identity is the
`module_id` it claims. Anyone holding the secret (any module's NVS, a bench board, a
backup of `nvs_config.csv`) can send heartbeats as any module, request decisions as
any ACU, and enroll or reactivate members as any commissioned PEU (with a sponsor
card UID). The project goal that anyone can build a module makes the secret widely
held. `docs/iec62443_gap_analysis.md` records this as G1 with an mTLS plan (R1.2).

Recommendation: per-module client certificates with the module ID in the SAN, bound
to the claimed `module_id` on every call; until then, per-module HMAC keys derived
from a master secret and the module ID, so one leaked key speaks for one module.

#### SRV-DEV-02 (medium): Replay store forgets nonces too early

`Store.Check` accepts `requested_at` within ±60 s of the server clock (`replay.go:69`)
but remembers a nonce for 60 s from when it was first seen (`replay.go:88`). If the
module's clock is ahead by *d* seconds, its request is valid until `requested_at`+60 s
= first sight + *d* + 60 s, but the nonce is forgotten at first sight + 60 s, leaving a
*d*-second replay window (S1: accepted again at +61 s with *d* = 30). The documented
restart window (`docs/security.md:79`) is separate and still applies.

Recommendation: keep each nonce until `max(now, requested_at) + window`.

#### SRV-DEV-03 (low): Heartbeats can be replayed

Heartbeats carry no nonce or timestamp, and `sequence` is not checked for progress
(`heartbeat_service.go:47`). S5: one signed HTTP heartbeat was accepted three times.
A captured heartbeat replayed after unplugging a module keeps it green on the
dashboard, with whatever `reader_ok`, `strike_ok` and `door_closed` it carried. TLS
makes capture hard; the gap matters once traffic can be read.

Recommendation: reject a `sequence` not greater than the last stored one for that
module since its last boot (uptime reset), or add `requested_at` to the heartbeat and
its projection.

#### SRV-DEV-04 (low): The transports authenticate different fields

On gRPC, the heartbeat signature covers only `module_id` and `sequence`
(`interceptors.go:47`); firmware version, IP, RSSI, heap, `reader_ok`, `strike_ok`,
`door_closed` and dropped-event count are protected by TLS alone. The access
projection omits `door_closed`, which is stored in `access_events`. On HTTP the whole
body is signed. Detail and fixes belong to the gRPC contract audit (04).

#### SRV-DEV-05 (low): Device-auth monitor churn

Each unsigned or badly signed call is logged (`middleware.go:67,81`) and recorded in
the monitor under the module ID it claims (cut to 64 characters, at most 256 IDs,
`device_auth_monitor.go:19-21`). An unauthenticated LAN client can evict the entry
for a real misconfigured module and fill the journal. Recommendation: rate-limit the
log line per peer, and keep monitor entries only for IDs that are commissioned.

Also noted, not a finding: without an HMAC secret (`local`, or `ci` without one) every
device route is unauthenticated and no nonce is required, as designed.

## 6. Layering and audit robustness

#### SRV-ARCH-01 (medium): Admin audit entries can be lost silently

`writeAudit` (`audit.go:29-46`) discards the store error, and every admin service
calls it after its own write transaction has committed. Unlike access events, whose
failures are counted and shown by `/admin/v1/health` and the dashboard, a failed
`audit_log` write leaves no trace at all, and a crash between the change and the
audit write loses the entry. For door decisions availability first is right; for
role, account, grant and module changes it means a privileged change can exist with
no record of who made it.

Recommendation: write admin audit entries in the same `writer.Do` transaction as the
change (fail the change if the entry cannot be written), or at least count failures
into the same health signal as access events.

#### SRV-ARCH-02 (low): Credential hashing in the HTTP layer

Admin card attach hashes in `httpapi` (`credentialHashFromUID`,
`member_access.go:268-275`) using its own copy of the secret
(`Dependencies.CredentialHashSecret`, `main.go:230`), while decisions and provisioning
hash in the service with the copy given to `AccessService` and `ProvisionService`
(`main.go:107,132`). Both call the canonical `HashCredentialID` with the same variable
today, so there is no mismatch, but hazard #1 now depends on `main.go` passing the
same secret three times, and the HTTP layer holds a business secret.

Recommendation: move parsing and hashing into `MemberAccessService.AttachCredential`
and drop the secret from `httpapi.Dependencies`.

#### SRV-ARCH-03 (low): Refused privileged actions are audited inconsistently

Refusals are audited for account creation outside the caller's permissions
(`admin_user_service.go:96`), password resets, member links to self, and every held-scope
grant or revoke failure, but not for role assignment, enable/disable or expiry refused
by the subset, outranks or last-admin rules (`admin_user_service.go:158-171,210-229`).
Requests rejected by the route guards (401/403) are never audited.

Recommendation: audit every refusal in the account and role services with a reason;
audit route-guard 403s for mutating routes.

Also noted: `main.go:122` says the expiry worker "transitions member records to
'expired'"; the state is `inactive`, then `archived`.

## 7. Deployment on epiphany

Checked on 2026-12-03 over ssh as the login user, read-only, no sudo: service state,
unit file, file modes, the boot journal, and a copy of the binary inspected locally
with `go version -m` and `govulncheck -mode binary`. The env file and database were
not read (mode 0600, owner `portunus`).

| Item | Observed |
|------|----------|
| Host | Raspberry Pi 5, aarch64, 4 GB, up 2 weeks |
| Service | `portunus-server` active since 2026-12-02 16:17 PST, 0 restarts |
| Binary | `/opt/portunus/bin/portunus-server`, go1.27.1, `GOARCH=arm64`, `CGO_ENABLED=0`, `vcs.revision=bdf4875` (2026-12-02 15:51 PST), `vcs.modified=false`; previous binary kept as `.prev` |
| Startup log | prod: TLS on `:8443`, gRPC on `:50051`, HSTS on, HMAC on both transports, reflection off |
| Files | `/etc/portunus/portunus.env` 0600 `portunus`; DB, WAL and SHM 0600 `portunus`; one pre-deploy backup (2026-11-30) 0600 in a root-owned directory |

#### SRV-DEP-01 (medium): The deployed server carries the standard-library vulnerabilities

`govulncheck -mode binary` on the deployed binary reports the same 12 vulnerabilities
as [SRV-TOOL-01](#srv-tool-01-medium-reachable-standard-library-vulnerabilities-build-toolchain-not-pinned)
(net/http, HTTP/2, crypto/tls, crypto/x509, html/template; fixed in Go 1.27.2 to
1.27.4). The admin console on `:8443` and the module port `:50051` both run on the
affected TLS and HTTP/2 code.

Recommendation: update local Go, rebuild with `task build:server:arm64`, redeploy.

#### SRV-DEP-02 (low): The systemd sandbox is minimal

The unit sets `NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`,
`ReadWritePaths=/var/lib/portunus` and `PrivateTmp`, and nothing else.
`systemd-analyze security` rates it 8.3 ("EXPOSED"). There is no `MemoryMax`, so the
memory growth in GRPC-SEC-01 is limited only by the 4 GB host.

Recommendation: add `CapabilityBoundingSet=`, `PrivateDevices=yes`,
`ProtectKernelTunables/Modules/Logs=yes`, `ProtectControlGroups=yes`,
`ProtectClock=yes`, `RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX`,
`RestrictNamespaces=yes`, `LockPersonality=yes`, `MemoryDenyWriteExecute=yes`,
`SystemCallFilter=@system-service`, `SystemCallArchitectures=native`, `UMask=0077`,
and `MemoryMax=` (for example 1G), then recheck the score. `ReadOnlyPaths=/etc/portunus`
documents intent.

#### SRV-DEP-03 (low): The first-run password file is still on disk

`/var/lib/portunus/initial-admin-password.txt` was written at the 2026-12-02 16:17
start and is still there. The server's own log tells the operator to delete it after
first login. It is mode 0600 `portunus`, so only the service user and root can read it,
but it is a live credential if `admin` has not yet changed its password, and it goes
into any copy of `/var/lib/portunus`.

Recommendation: sign in, change the password, delete the file. In code, consider
having a successful password change for the bootstrap account remove it.

#### SRV-DEP-04 (info): Deployed state

- The boot journal shows migrations 0001 to 0039 applied and "FIRST RUN — initial admin
  account created" at the 2026-12-02 start: the database was created new then. The
  2026-11-30 pre-deploy backup (4.8 MB) holds the earlier data. If the reset was not
  intended, that backup is the copy to keep.
- `bdf4875` predates `0040_member_activate.sql` on `main`, so member activation by an
  account is not available on epiphany yet.
- Not checked (needs sudo or the env file): whether `PORTUNUS_HMAC_SECRET` and
  `PORTUNUS_CREDENTIAL_HASH_SECRET` still share one value, an open item from
  2026-11-25. Check by comparing SHA-256 fingerprints on the host.

## Docs drift

| Claim | Where | What the code does |
|-------|-------|--------------------|
| "`ProvisionCredential` has no nonce" | `docs/iec62443_gap_analysis.md:95` | Provision requests carry a nonce and `requested_at`, are in the HMAC projection and go through the shared replay store on both transports (`interceptors.go:56`, `server.go:439`). Stale |
| "Heartbeat `sequence` is signed but not checked for monotonicity" | same | Correct (SRV-DEV-03) |
| Line refs `main.go:250`, `server.go:257` for TLS config | `docs/iec62443_gap_analysis.md:75` | Now `main.go:279`, `server.go:298` |
| Replay rejection "(60 s window)", only gap is restart | `docs/security.md:42,79` | Also replayable when the module clock is ahead (SRV-DEV-02) |
| "unauthorized admin API access (bcrypt passwords, server-side sessions, RBAC)" with lockout implied | `docs/security.md` threat model | Lockout bypassable in parallel (SRV-AUTH-02); sign-ins unaudited (SRV-AUTH-01) |
| "Records are kept ... console sessions and replaced role permission rows are still deleted" | `docs/security.md` table | Matches code |
| Expiry worker moves records to "expired" | `main.go:122` comment | `inactive`, then `archived` |
| Global notes mention "mTLS" for the backend | user notes, not repo docs | No client certificates anywhere (SRV-DEV-01); repo docs (`README.md:78`) state this correctly |

## Not done in this pass

- On epiphany, anything that needs sudo: the env file (secret fingerprints), the
  database schema, and the firewall rules.
- gRPC contract, codegen sync, client deadlines, keepalive behavior, packet capture and
  network fault injection are Audit 04.
- The admin UI was exercised through the existing test harness and `curl`, not a
  browser; template XSS was not probed beyond the CSP and `html/template` use.
- No load test of the single-connection pool under concurrent admin and device
  traffic (DB-OPS-02 stands on code reading and query plans).
