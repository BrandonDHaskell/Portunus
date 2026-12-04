# Audit 04: gRPC device link

Status: draft for review, 2026-12-03. Branch `docs/system-audit`, base `main` at `59e2691`.

State after the credential model reset, and the phase that fixes each finding: [remediation plan](remediation_plan.md#finding-tracker).

This audit covers the link between access modules and the server: the proto contract
and both generated bindings, each RPC from firmware call site to server handler, how
the link behaves at run time, and under delay and failure, including on the bench
ESP32-S3. Transport findings already made from one side are in
[Audit 02](02_server.md) (server) and [Audit 03](03_firmware.md) (firmware) and are
only cross-referenced. Rules are added to [business_rules.md](business_rules.md).

Severity scale as in the earlier audits.

## Contents

- [Method and evidence](#method-and-evidence)
- [Findings summary](#findings-summary)
- [1. Contract and codegen](#1-contract-and-codegen)
- [2. RPC map](#2-rpc-map)
- [3. Runtime behavior](#3-runtime-behavior)
- [4. Faults and the bench](#4-faults-and-the-bench)
- [Docs drift](#docs-drift)
- [Not done in this pass](#not-done-in-this-pass)

## Method and evidence

| Step | What was run | Result |
|------|--------------|--------|
| Codegen sync | `task proto:check` (regenerates Go and Nanopb, diffs) | Up to date |
| Contract review | `proto/portunus/v1/portunus.proto`, `proto/nanopb/portunus.options` | Every string and bytes field bounded; retired fields `reserved` by number and name |
| Reply sizes vs firmware buffers | Script listing every reason and provision `detail` string the server can send, against Nanopb `max_size` | One overflow ([GRPC-CON-01](#grpc-con-01-low-one-peu-reply-does-not-fit-the-firmware-buffer)) |
| Shared vectors | HMAC projections and module IDs tested from both sides: Go tests in the race run (Audit 02), firmware host unit tier (Audit 03) | Pass |
| Wire parsers | Read `grpc_wire.cpp` and the nghttp2 callbacks in `grpc_client.cpp` | Bounds-checked; fail closed |
| Live server probes | `prod` profile on 127.0.0.1 with a throwaway cert and random secrets; a temporary Go client (`server/cmd/zz_grpcprobe`, deleted) signing as the firmware does | **G1** to **G4** |
| Wire capture | sudo was not available, so a user-space recording relay on 127.0.0.1 (scratchpad) between the probe client and the server, in place of `tcpdump` | **W1** |
| Delay injection | A user-space delay relay added temporarily to `scripts/hw_test.py` in front of the test server's gRPC port, in place of `tc netem` (no root, no effect on other traffic) | Section 4 |
| Bench | `task test:firmware:hardware:net PORT=/dev/ttyACM0` (bench ESP32-S3 on lovelace, throwaway server, test CAs, injected card reads), with the relay and one temporary test added, then reverted | 8/8 tests pass; **B1** to **B4** |

All temporary code (probe client, relay, test case, two runner fixes) was removed and
`git status` is clean apart from these docs. The bench board now runs the hardware
test app, not your previous image; its NVS was not touched.

Probe results:

| ID | What | Result |
|----|------|--------|
| G1 | Signed heartbeat, then the same signature with firmware version, IP, `reader_ok`, `strike_ok`, `door_closed` changed | Both `OK`; the forged values were stored in `module_heartbeats` |
| G2 | Signed access request, then another with `door_closed` flipped under a valid projection signature | Both `OK`, response signature trailer present; the flipped value stored in `access_events` |
| G3 | Unsigned heartbeat with a 1 MiB and a 4 MiB `module_id`; 5 MiB | `Unauthenticated` for both (after decoding); `ResourceExhausted` at 5 MiB |
| G4 | 64 parallel unsigned 4 MiB calls on one connection | All `Unauthenticated` in 195 ms; server RSS 26 MB to 186 MB |
| W1 | Recorded both directions of the probe session | First byte of each direction a TLS handshake record; ALPN `h2` visible in the ClientHello (as expected); no module ID, card ID, projection text, reason code, RPC name or signature header in clear |
| B1 | Bench, server replies delayed 4 s: 4 unknown cards then the enrolled card A, then card B after A's timeout | Decisions were paired with the wrong reads: the 4th unknown card's deny answered B, A's grant was then ignored |
| B2 | Bench, server replies delayed 3 s, B tapped 150 ms after A's timeout | **Door unlocked for 5.1 s on A's late grant while B was the pending read**; B's own deny ignored later (section 4) |
| B3 | Bench, same, B tapped 700 ms after A's timeout | A's grant arrived 0.4 s after its timeout with nothing pending: ignored, strike stayed locked (the designed behavior) |
| B4 | Bench, existing tests: wrong CA, link drop, Wi-Fi stop/start, stacks | All pass; lowest stack margin `heartbeat` 964 bytes |

## Findings summary

| ID | Severity | Finding |
|----|----------|---------|
| [GRPC-LOG-01](#grpc-log-01-medium-late-grant-opens-the-door-for-the-next-card-on-hardware) | medium | Confirmed on hardware: a late grant opened the strike for the next, unauthorized card (FW-LOG-01) |
| [GRPC-SEC-01](#grpc-sec-01-medium-unauthenticated-callers-can-make-the-server-buffer-4-mib-per-call) | medium | Unauthenticated callers can make the server read and decode 4 MiB per call, with no stream or connection limit, before the HMAC check |
| [GRPC-TEST-01](#grpc-test-01-medium-the-hardware-network-tier-no-longer-runs) | medium | The hardware network tier no longer runs: it commissions a `pm-` module onto a door and calls the retired approve endpoint |
| [GRPC-AUD-01](#grpc-aud-01-low-the-server-logs-grants-the-module-never-acted-on) | low | No deadline crosses the link: the server decides and logs a grant after the module gave up on it |
| [GRPC-INT-01](#grpc-int-01-low-the-signature-does-not-cover-every-field) | low | Projection signatures leave heartbeat health fields and `door_closed` unsigned; forged values are stored (G1, G2) |
| [GRPC-CON-01](#grpc-con-01-low-one-peu-reply-does-not-fit-the-firmware-buffer) | low | The PEU's "duplicate pending" reply is 64 characters against a 63-character buffer, so the PEU shows a comm error |
| [GRPC-OPS-01](#grpc-ops-01-info-status-codes-are-used-inconsistently) | info | Unknown modules get `OK` with `known=false` on access but `NotFound` on provision; firmware treats every non-OK the same |
| [GRPC-POS-01](#grpc-pos-01-info-positive-controls) | info | Positive controls confirmed |

---

## 1. Contract and codegen

- One service, `PortunusService`, three unary RPCs: `SendHeartbeat`, `RequestAccess`,
  `ProvisionCredential`. No streaming.
- `task proto:check` regenerates both bindings and finds no drift.
- Append-only rules hold: `ProvisionCredentialRequest` reserves fields 1, 3, 4, 6, 7 by
  number and name; `ProvisionStatus` reserves 1 and 6.
- Every string and bytes field has a Nanopb `max_size`, so the firmware never
  allocates. The server enforces none of these limits on input; it enforces its own
  (module ID format at commissioning, UID length 1 to 10 at provisioning).
- Server reason codes are tested against the Nanopb limit
  (`decision_reasons_test.go:121`); provision `detail` strings are not.

#### GRPC-CON-01 (low): One PEU reply does not fit the firmware buffer

`ProvisionCredentialResponse.detail` is `max_size:64` (63 characters plus NUL). The
server's detail for a card already on a pending member, "credential already assigned
to a member that has not scanned yet" (`provision_service.go:251`), is 64 characters.
Nanopb rejects it (`string overflow`, `pb_decode.c:1606`), and `handle_provision`
turns a decode failure into `PROVISION_RESULT_COMM_ERROR`
(`server_comm.cpp`, provision handler). The sponsor sees a communication error
instead of "already enrolled, waiting for a door"; the server's audit entry records
the refusal correctly.

Recommendation: shorten the string or raise `max_size`, and add a test like the reason
test that checks every `detail` against the options file.

## 2. RPC map

| RPC | Firmware call site | Signed projection | Server path | Replay check | Response signed |
|-----|--------------------|-------------------|-------------|--------------|-----------------|
| `SendHeartbeat` | `server_comm.cpp` `handle_heartbeat` (every 10 s, and before a signed request if the clock is unsynced or older than 1 h) | `heartbeat\|module_id\|sequence` | interceptor → `HeartbeatService.Record` | none | no; its `server_time` sets the module clock |
| `RequestAccess` | `handle_credential` per card read | `access\|module_id\|credential_id\|nonce\|requested_at` | interceptor (signature, nonce, ±60 s) → `AccessService.Decide` | yes | yes, trailer `x-portunus-sig` over `access_resp\|…\|nonce\|granted` |
| `ProvisionCredential` | `handle_provision` per confirmed sponsor flow (PEU) | `provision\|module_id\|hex(sponsor)\|hex(member)\|nonce\|requested_at` | interceptor → `ProvisionService.Provision` | yes | no |

Firmware handling: any transport error, non-OK status, decode failure or (for access)
bad response signature becomes a deny or a comm error. One RPC at a time per module,
in the order events were queued.

#### GRPC-OPS-01 (info): Status codes are used inconsistently

An uncommissioned module gets `OK` with `known=false` (and a signed deny) from
`RequestAccess`, but `NotFound` from `ProvisionCredential` (`grpcapi/server.go`).
Firmware treats every non-OK status alike, so an uncommissioned PEU shows a comm
error rather than "not commissioned". Harmless; worth aligning when the PEU gets a
"not commissioned" indication.

## 3. Runtime behavior

Server (`main.go:254-288`): interceptors `Logging` → `HMAC`; keepalive
`MaxConnectionIdle 5m`, `Time 2m`, `Timeout 20s`; enforcement `MinTime 30s` with pings
allowed without streams; TLS 1.2+, ALPN `h2`; reflection off in prod; default message
and stream limits.

Firmware (`grpc_client.cpp`, `server_comm.cpp`): one TLS connection with the pinned CA
and hostname check; SETTINGS `MAX_CONCURRENT_STREAMS 2`, window 65535; connect and RPC
timeouts each `PORTUNUS_SERVER_REQUEST_TIMEOUT_MS` (5 s); exponential reconnect
backoff 1 s to 30 s; a PING after 30 s with no traffic, and the connection dropped if
it is not acknowledged. The ping interval meets the server's 30 s minimum. Heartbeats
every 10 s keep the connection out of the 5 min idle limit.

#### GRPC-SEC-01 (medium): Unauthenticated callers can make the server buffer 4 MiB per call

The HMAC check is a unary interceptor, so it runs after gRPC has read and decoded the
whole message. The server sets no `MaxRecvMsgSize` (default 4 MiB, against device
messages under 200 bytes and a 4 KiB cap on the HTTP device path), no
`MaxConcurrentStreams`, and no connection limit. G4: 64 parallel unsigned 4 MiB calls
on one connection took the server from 26 MB to 186 MB resident in 195 ms, all
rejected. Anyone on the module network can repeat that on many connections; epiphany
has 4 GB. The server stays correct but can be pushed into memory pressure or the OOM
killer, which takes every door's decisions with it.

Recommendation: `grpc.MaxRecvMsgSize(4096)`, `grpc.MaxConcurrentStreams(4)`, a listener
connection limit, and an `InTapHandle` that rejects calls with no `x-portunus-sig`
metadata before the message is read.

#### GRPC-INT-01 (low): The signature does not cover every field

Confirmed at run time what SRV-DEV-04 found in code: under one valid projection
signature, a heartbeat's firmware version, IP and health flags, and an access
request's `door_closed`, can be anything, and the server stores them (G1, G2). TLS is
the only protection, so this matters only against someone who can terminate or
replay TLS, or who holds the fleet secret anyway.

Recommendation: extend the heartbeat and access projections to every field (with new
vectors in `proto/testdata/hmac_vectors.txt` and both sides' tests), or sign the
encoded message bytes as the HTTP path does.

#### GRPC-AUD-01 (low): The server logs grants the module never acted on

The firmware sends no `grpc-timeout`, and the server does not check whether the caller
is still waiting. In B1 the server decided card A at 22.6 s and recorded
`credential_allowed`; the module had already shown a deny at 16 s and ignored the
grant. The access log then says a door was opened that was not. With GRPC-LOG-01 the
reverse also happens: the log shows A granted and B denied, while the door opened for
B.

Recommendation: send `grpc-timeout` from the firmware (the RPC timeout); have the
server skip deciding when the context is already done; later, have the module report
whether a decision was acted on.

## 4. Faults and the bench

The bench run used the existing network hardware tier: a throwaway `ci` server with
test CAs and random secrets, the production firmware composition on the board, card
reads injected as `EVENT_CREDENTIAL_READ` (the same event the reader task publishes),
and the strike watched on its sense jumper. A temporary relay delayed the server's
replies to the module; new connections were left undelayed for 3 s so TLS could
complete.

#### GRPC-LOG-01 (medium): Late grant opens the door for the next card, on hardware

B2, from the board's serial log (`t` from the first injected read):

| t (s) | Event |
|-------|-------|
| 0.0 | 4 unknown cards and the enrolled card A read |
| 3.7, 7.0, 10.2, 13.6 | `ACCESS DENIED … credential_not_found` for the 4 unknown cards |
| 16.0 | `No access decision within 16000 ms (1 pending); showing deny` (A) |
| 16.2 | unknown card B read |
| 17.2 | `ACCESS GRANTED — credential=3db124c2` (A's fingerprint), `Strike ENERGIZED (unlocked)` |
| 22.3 | strike locked (hold 5.1 s) |
| 28.7 | `Ignoring DENY with no pending request` (B's own decision) |

The door opened for 5.1 s with card B at the reader. B1 showed the other half of the
same defect: when a deny for another card arrives first, it answers B (B is shown the
wrong card's result) and the real grant for A is then discarded. B3 confirmed the
designed case: a late grant with nothing pending is ignored.

Each server reply took about 3.3 s here, so five queued reads were enough. On a real
door the same happens with fewer reads when the link is slow (each RPC may take up to
connect + 5 s) or a heartbeat is in flight. See FW-LOG-01 for the fix (match decisions
to reads by sequence or fingerprint, drop reads older than the decision timeout).

#### GRPC-TEST-01 (medium): The hardware network tier no longer runs

`task test:firmware:hardware:net` failed twice before reaching the board:

1. It commissions `MODULE_ID = "pm-02000000beef"` onto a door (`scripts/hw_test.py:66`,
   `enroll`). Since `736dfa9` a `pm-` ID is a PEU, and a PEU cannot have a door.
2. It calls `POST /admin/v1/members/{uuid}/approve`, which now returns 410
   `approval_retired`.

With `ac-02000000beef` and the approve call removed (temporarily), all 8 tests pass.
The tier needs a board, so it is not in CI and the breakage went unnoticed; it is the
only end-to-end test of TLS pinning, HMAC, the credential seam (hazard #1) and the
strike on real hardware.

Recommendation: apply those two changes, and add a host-only smoke of `hw_test.py`'s
server setup (build, start, enroll against the current API, no board) to CI so the
runner cannot drift from the admin API again.

#### GRPC-POS-01 (info): Positive controls

- Codegen in sync; every field bounded; append-only discipline kept.
- Wire is TLS from the first byte; nothing identifying crosses in clear (W1).
- With the wrong CA the module fails closed and recovers when the right cert returns;
  a dropped link denies locally as `no_network` and reconnects unaided (B4).
- The firmware's framing and trailer parsing is bounds-checked, treats an unparsable
  `grpc-status` as an error, and rejects compressed or truncated frames.
- Response signatures bind the decision to the request nonce; HMAC vectors and module
  ID vectors are tested on both sides.

## Docs drift

| Claim | Where | What the code does |
|-------|-------|--------------------|
| "the server commissions only `pm-` + 12 hex" | `scripts/hw_test.py:64-65` comment | `ac-` or `pm-`, and the prefix sets the type (GRPC-TEST-01) |
| Hardware README runner steps | `access_module/test/hardware/README.md` | Runner fails before flashing (GRPC-TEST-01) |
| Late grant "is ignored, so the door never unlocks after the user was shown a deny" | `main/Kconfig.projbuild:394-396` | Disproved on hardware (GRPC-LOG-01, B2) |
| `docs/security.md` lists gRPC over TLS with HMAC as protecting device traffic | `docs/security.md` | True; the projection leaves some fields unsigned (GRPC-INT-01) |

## Not done in this pass

- Kernel-level packet capture and `tc netem` (sudo was not available without a
  password); user-space relays were used instead, which see the same bytes and delay
  them per connection, but do not model loss or reordering.
- Packet loss and reordering on the link; a server restart mid-RPC.
- Fuzzing the firmware's HTTP/2 and gRPC parsing with a hostile server (the parsers
  were reviewed, not fuzzed).
