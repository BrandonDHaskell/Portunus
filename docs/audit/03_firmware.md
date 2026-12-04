# Audit 03: Access module firmware

Status: draft for review, 2026-12-03. Branch `docs/system-audit`, base `main` at `59e2691`.

State after the credential model reset, and the phase that fixes each finding: [remediation plan](remediation_plan.md#finding-tracker).

This audit covers the ESP32-S3 firmware in `access_module/`: build graph and profiles,
FreeRTOS layout, the hardware drivers, the two state machines (access point and PEU),
the server link, and platform security. It is based on the code, two compile-only
builds, and the host test tiers. The bench board was not flashed in this pass, by
your choice; on-hardware fault tests move to Audit 04. Server-side findings are in
[Audit 02](02_server.md). Rules extracted here are added to
[business_rules.md](business_rules.md).

Severity scale as in Audits 01 and 02.

## Contents

- [Method and evidence](#method-and-evidence)
- [Findings summary](#findings-summary)
- [1. Build graph and profiles](#1-build-graph-and-profiles)
- [2. FreeRTOS layout](#2-freertos-layout)
- [3. Hardware drivers](#3-hardware-drivers)
- [4. Business logic](#4-business-logic)
- [5. Platform security](#5-platform-security)
- [Docs drift](#docs-drift)
- [Not done in this pass](#not-done-in-this-pass)

## Method and evidence

| Step | What was run | Result |
|------|--------------|--------|
| Prod compile | `task firmware:compile:prod` (ESP-IDF v5.5.6, `build/ci-prod`, then `assert_secure_build.sh --prod` and `sbom:firmware`) | Pass; image 1,104,416 bytes in a 1,572,864-byte `factory` partition (70%); SBOM written |
| CI compile | `task firmware:compile:ci` (`build/ci`) | Pass |
| Dev profile | Read `sdkconfig.defaults.dev` (not built: `firmware:build:dev` rewrites the working `sdkconfig` and `build/`) | Section 1.2 |
| Compiled security config | `grep` of `build/ci-prod/config/sdkconfig.h` for secure boot, flash and NVS encryption, ROM download mode, JTAG, rollback | Section 5 |
| Component graph | `REQUIRES` / `PRIV_REQUIRES` of every first-party `CMakeLists.txt`; `project_description.json` | 128 components, 19 first-party; section 1.1 |
| Task inventory | `grep` for `xTaskCreate`, queues, semaphores, timers, ISRs | Section 2 |
| Host unit tier | `task test:firmware:unit` | 14/14 test programs pass |
| Component tier | `task test:firmware:component` (IDF linux target, eight variants, then clang-tidy 23.1.4 over 17 first-party files) | All pass; clang-tidy clean. GCC warns about unused helpers in `test_server_comm_main.cpp` in variants that do not use them (test code only) |
| Behavior probe | **F1**: temporary test added to `test/component/main/test_main.cpp`, run in the tier above, then reverted (`git checkout`) | See [FW-LOG-01](#fw-log-01-medium-a-late-grant-for-one-card-can-open-the-door-for-the-next) |

The working `sdkconfig`, `build/` and `nvs_config.csv` were not touched.

## Findings summary

| ID | Severity | Finding |
|----|----------|---------|
| [FW-SEC-01](#fw-sec-01-high-no-secure-boot-flash-or-nvs-encryption-debug-ports-open) | high | No secure boot, flash or NVS encryption, ROM download mode open, USB-JTAG on: any module yields the fleet HMAC secret and Wi-Fi PSK, and accepts any firmware (known: gap G2, by decision) |
| [FW-LOG-01](#fw-log-01-medium-a-late-grant-for-one-card-can-open-the-door-for-the-next) | medium | A grant that arrives after its card's decision timeout opens the door if any other card is waiting for a decision |
| [FW-HAL-01](#fw-hal-01-medium-the-strike-pin-is-unconfigured-for-most-of-boot-and-after-a-halt) | medium | The strike GPIO is left unconfigured (no pull) through NVS load and Wi-Fi connect, up to about 15 s per boot, and forever after an early halt; the locked state then depends on undocumented external wiring |
| [FW-AV-01](#fw-av-01-medium-boot-failures-halt-without-reboot) | medium | Boot failures "halt" by returning from `app_main`: no reboot, no watchdog, the door stays dead until someone power-cycles it |
| [FW-LOG-02](#fw-log-02-medium-no-forced-door-or-held-open-detection) | medium | No forced-door or held-open detection: a door opened without a grant is not reported as an event |
| [FW-SEC-02](#fw-sec-02-medium-no-update-path-and-no-version-identity) | medium | No OTA, rollback or anti-rollback (known: G3), and every image reports firmware version `0.1.0-mvp` |
| [FW-BLD-01](#fw-bld-01-low-the-deployable-image-depends-on-an-untracked-file) | low | `firmware:build:prod` folds the untracked `sdkconfig.defaults.local` (variant, pins, timings) into the deployable image; CI's prod compile does not |
| [FW-OPS-01](#fw-ops-01-low-only-the-fsm-task-is-watched) | low | Only the FSM task is on the task watchdog; a wedged comm, Wi-Fi or reader task is never recovered (known: G9) |
| [FW-SEC-03](#fw-sec-03-low-log-fingerprints-are-reversible) | low | The card "log fingerprint" is an unkeyed 32-bit FNV-1a of the UID, reversible by brute force; denies are logged at WARN, so prod logs carry it |
| [FW-SEC-04](#fw-sec-04-info-module-identity-is-public) | info | The module ID is a hash of the factory MAC, which the module broadcasts over Wi-Fi: identity is public, so authentication rests entirely on the shared secret |
| [FW-BLD-02](#fw-bld-02-info-dead-configuration) | info | `PORTUNUS_DEFAULT_ROLE_ID` (Kconfig, default `guest`) is not read anywhere |
| [FW-POS-01](#fw-pos-01-info-positive-controls) | info | Positive controls confirmed |

---

## 1. Build graph and profiles

### 1.1 Components

First-party components and what they require (`CMakeLists.txt`):

| Layer | Component | Requires |
|-------|-----------|----------|
| Composition | `main` | FSMs, event bus, types, config, clock; drivers and services privately |
| Core | `system_fsm`, `provisioning_fsm` | interfaces, types; privately event bus, config, **wifi_mgr** |
| Drivers | `reader_mfrc522`, `access_point_gpio`, `feedback_led`, `arm_button_gpio` | interfaces, config, types, IDF `driver` |
| Services | `event_bus`, `heartbeat_service`, `server_comm`, `grpc_client`, `wifi_mgr`, `wifi_reconnect`, `net_info` | FreeRTOS, IDF networking/TLS, types, config, NVS |
| Shared | `portunus_types`, `portunus_config`, `portunus_interfaces`, `portunus_nvs`, `portunus_clock`, `portunus_proto` (Nanopb) | none upward |

Layering holds: drivers depend on nothing above them, FSMs see hardware only through
`I*` interfaces, and no driver talks to the network. One exception to "everything over
the event bus": both FSMs call `wifi_mgr_is_connected()` directly
(`system_fsm.cpp:131,527`) to set the `network` capability. It is a read of a flag, not
a command, and is harmless.

### 1.2 Profiles

| | prod (`sdkconfig.defaults.prod`) | dev (`.dev`) | ci (`.ci`) |
|---|---|---|---|
| TLS | on, CA pinned, hostname checked | on, **verification off** | on, verification off, no CA |
| HMAC on requests and responses | on | off | off |
| NVS missing | halt | fall back to Kconfig `DEV_*` (SSID, empty PSK, host `10.0.0.59`) | fall back (`ci.invalid`) |
| Log level | WARN max (asserted) | default | default |
| Task watchdog | panics; FSM task subscribed (asserted) | default | default |
| Secure boot, encryption | none | none | none |

`assert_secure_build.sh --prod` fails the build if a prod image has dev mode, TLS
verification off, HMAC off, no CA pin, no Wi-Fi, no watchdog panic, or logs above WARN.
It does not check platform security (section 5), by decision.

#### FW-BLD-01 (low): The deployable image depends on an untracked file

`firmware:build:prod` builds with `sdkconfig.defaults;sdkconfig.defaults.local;sdkconfig.defaults.prod`.
`sdkconfig.defaults.local` is not in git. It sets the variant (on this workstation:
PEU), every pin, the strike hold time, poll intervals and the request timeout. CI's
`firmware:compile:prod` omits it, so CI proves the security overlay but compiles a
different board from the one deployed, and a door's image cannot be rebuilt from git.

Recommendation: track one overlay per board kind (for example
`sdkconfig.defaults.board-acu-v1`) and name it in the build task, keeping `local` for
bench experiments only; have CI compile each tracked board overlay with prod.

## 2. FreeRTOS layout

No ISRs and no software timers: every input is polled. Tasks are not pinned to a core.

| Task | Owner | Priority | Stack | Waits on |
|------|-------|----------|-------|----------|
| `fsm` | `SystemFSM` / `ProvisioningFSM` | 5 | 4096 | own queue (8), 100 ms poll; task watchdog in prod |
| event dispatcher | `event_bus` | 5 | 4096 | bus queue; delivers to subscribers under a mutex |
| `credential_poll` | FSM | 4 | 4096 | reader every 250 ms; 5 s recovery probe when degraded |
| heartbeat | `heartbeat_service` | 3 | 3072 | 10 s interval |
| Wi-Fi reconnect | `wifi_mgr` | 3 | 3584 | Wi-Fi events, backoff |
| LED pattern | `feedback_led` | 3 | 2048 | pattern steps |
| `server_comm` | `server_comm` | 2 | 10240 | own queue (8); one RPC at a time, in order |

Subscribers never block the dispatcher: they copy into their own queue with a 0 or
10 ms timeout, and a full queue is counted and answered (a deny for a card read, an
error for a provision, a drop for a heartbeat). Lost events are shown on the LED and
reported in heartbeats (`dropped_events`).

#### FW-OPS-01 (low): Only the FSM task is watched

Only the FSM task subscribes to the task watchdog (`system_fsm.cpp:488`). If
`server_comm` blocks inside a TLS or HTTP/2 call past its own timeouts, or the reader
SPI wedges, the door keeps denying (fail-secure) but never recovers. Known as G9 in
`docs/iec62443_gap_analysis.md`.

Recommendation: a liveness counter per task, checked by the FSM loop, with a
controlled reboot when one stops advancing.

## 3. Hardware drivers

- **Strike** (`door_strike.cpp`): energized means unlocked, so the design assumes a
  fail-secure strike. Init writes the inactive level before enabling the output; the
  pad is configured input-output so every energize and de-energize is read back; a
  mismatch on unlock is reported as a failure (not a grant) and a mismatch on lock
  raises `STRIKE_FAULT`, retried every 100 ms poll until it clears.
- **Reed switch:** polled each FSM loop with debounce; absent switch means "not open".
- **Reader** (`reader_mfrc522`): card errors and hardware errors are separated; five
  hardware errors in a row mark the reader degraded, then a 5 s probe brings it back.
  Both transitions are published and reported in heartbeats.
- **LED:** pattern task; absent LED degrades to logs.

#### FW-HAL-01 (medium): The strike pin is unconfigured for most of boot and after a halt

`app_main` loads NVS, then calls `wifi_mgr_start()`, which blocks until an IP or
`PORTUNUS_WIFI_CONNECT_TIMEOUT_MS` (default 15 s), and only then constructs the FSM
that initializes the strike (`main.cpp:174-221, 271-291`). Until then GPIO
`PORTUNUS_DOOR_STRIKE_PIN` is in its reset state, and `door_strike_init` leaves pulls
disabled (`door_strike.cpp`). Every early "System halted" path (NVS missing in prod,
MAC read, Wi-Fi init, event bus) returns before the strike is ever configured. After a
panic or watchdog reset the pin floats again until the next init.

Whether the door is locked in those windows depends on the relay or MOSFET stage
having its own pull to the inactive level. With `PORTUNUS_DOOR_STRIKE_ACTIVE_LOW=y`, a
pad that floats or is pulled low reads as "unlock". Nothing in the docs states the
wiring requirement.

Recommendation: initialize the strike (inactive level, output) first in `app_main`,
before NVS and Wi-Fi; document the required external pull to the inactive level per
polarity; consider `gpio_hold_en` so the level survives a software reset.

## 4. Business logic

### 4.1 Access point (`SystemFSM`)

1. A card read is published by the poll task; the FSM counts it as pending and starts
   a decision deadline (`ACCESS_DECISION_TIMEOUT_MS`, default 16 s).
2. `server_comm` takes reads in order, syncs the clock with a heartbeat if needed,
   sends `RequestAccess` signed over the projection with a fresh 16-byte nonce, and
   verifies the server's response signature, which is bound to that nonce. Any
   failure (no Wi-Fi, RPC error, bad status, decode error, bad signature, full queue)
   becomes a deny.
3. The FSM ignores a decision when nothing is pending; otherwise a grant energizes the
   strike, reads it back, and holds for `UNLOCK_HOLD_MS` (default 5 s); the door
   closing after opening re-locks early.
4. On deadline expiry the FSM shows a deny and forgets every pending read.

There is no offline mode: with the server or network down every card is denied
after the timeout (fail-secure; offline allow-list is a stated future target).

#### FW-LOG-01 (medium): A late grant for one card can open the door for the next

The FSM matches decisions to reads by count only (`track_decision`,
`system_fsm.cpp:549-575`), not by card. The decision event carries the card's log
fingerprint (`credential_id`), but it is only logged.

The Kconfig help for the decision timeout says a later grant "is ignored, so the door
never unlocks after the user was shown a deny" (`Kconfig.projbuild:392-399`). That holds
only if nothing else is pending. And a read can take longer than 16 s in
`server_comm`: it waits behind any in-flight heartbeat (up to connect + RPC, 10 s), then
a clock-sync heartbeat and the access RPC, each up to connect + RPC timeouts; the
firmware's own stop timeout budgets `4 × PORTUNUS_SERVER_REQUEST_TIMEOUT_MS` = 20 s for
one card read (`server_comm.cpp:156-159`).

Probe F1: card A read, decision timeout passes (deny shown), card B read, then a grant
whose fingerprint is not B's arrives. Result: `unlocks=1 strike_energized=1`. The door
opened while B, not A, was at the reader.

Impact: on a slow or flaky link, a person whose card is not authorized (or a
tailgater who taps any card) can be let in by an earlier user's late grant. The
server's access log will show A granted and B denied.

Recommendation: give each read a sequence number (or use its fingerprint), carry it
through `server_comm`, and have the FSM act only on the decision for the read it is
waiting for; have `server_comm` drop a read already older than the decision timeout
before sending it; bound one read's total comm time below the decision timeout.

#### FW-LOG-02 (medium): No forced-door or held-open detection

The reed switch is used for early re-lock and as a `door_closed` flag in heartbeats
(every 10 s, a snapshot). A door opening while the strike is locked (forced, or a
latch that failed) and a door left open past the hold time raise no event, no LED
state, and nothing in `access_events`. Searches for forced or held-open handling in
firmware and server found none.

Recommendation: treat "opened while not unlocked by a grant" and "open longer than N
seconds" as alarm events sent to the server as their own RPC or access-event reason,
and show them on the dashboard.

#### FW-AV-01 (medium): Boot failures halt without reboot

`app_main` handles NVS init failure, missing prod NVS config, MAC read failure, Wi-Fi
init or start failure, event bus init failure, FSM init or start failure by logging
"System halted" and returning (`main.cpp:167-318`). No task exists yet to feed a
watchdog, so the chip idles forever: the door is dead (and see FW-HAL-01) until someone
power-cycles it, even for a transient fault. Separately, `nvs_flash_init` returning
"no free pages" or "new version" erases the whole NVS partition (`main.cpp:106-109`),
which wipes the provisioned secret and server address and then halts in prod.

Recommendation: after a halt cause that may be transient, `esp_restart()` after a
backoff (keep a boot-failure counter in RTC memory to avoid a tight loop); keep the
strike initialized and locked either way; do not erase NVS automatically in prod.

### 4.2 Provisioning unit (`ProvisioningFSM`)

Flow (`provisioning_fsm.hpp`): with an arm button, SLEEP → IDLE → ARMED; without one,
always ARMED. Sponsor card, then member card (the sponsor's own card is ignored), then
the sponsor card again to confirm; any other card at confirm cancels. One
`ProvisionCredential` request carries both raw UIDs, signed, with a nonce. Every
waiting step times out after `ARM_TIMEOUT_MS` (30 s) and forgets the cards; results
show for `RESULT_DISPLAY_MS`; a reply outside `CAPTURE_SEND` is ignored. The response
is not signed (Audit 02, SRV-DEV-04 area; TLS only).

"Sponsor presence" is proven by presenting the sponsor card's UID twice. UID-only
cards are cloneable (a stated non-goal in `docs/security.md`), so anyone holding a
copy of an active member's UID can enroll new cards and reactivate lapsed members at
a PEU. This is a business-rule consequence, recorded as PEU-07.

### 4.3 Identity and configuration

- The module ID is `ac-` or `pm-` plus the first 12 hex digits of
  SHA-256(`{prefix}|{mac_hex}`) over the factory base MAC (`portunus_nvs.cpp`,
  `module_id.cpp`), matching the server's commissioning rule (MOD-02, MOD-03). A
  leftover NVS `module_id` is ignored.
- NVS namespace `portunus` must hold `wifi_ssid`, `wifi_psk`, `server_host`,
  `hmac_secret`, `grpc_port`; a missing key fails the whole load, and the staging copy
  is zeroed after use.

#### FW-SEC-04 (info): Module identity is public

The base MAC is sent in every Wi-Fi frame, so anyone in radio range can compute a
module's ID. This is fine as an identifier, but it means the ID adds nothing to
authentication: with the fleet secret (SRV-DEV-01, FW-SEC-01) a sender can claim any
module, and the IDs to claim are observable.

## 5. Platform security

Compiled prod configuration (`build/ci-prod/config/sdkconfig.h`):

| Control | State |
|---------|-------|
| Secure boot (`CONFIG_SECURE_BOOT`) | off |
| Flash encryption (`CONFIG_SECURE_FLASH_ENC_ENABLED`) | off |
| NVS encryption (`CONFIG_NVS_ENCRYPTION`) | off; `nvs_keys` partition reserved but unused |
| ROM download mode restriction | none |
| USB-Serial-JTAG | enabled (`CONFIG_USJ_ENABLE_USB_SERIAL_JTAG`), also a secondary console |
| App rollback / anti-rollback | off; single `factory` app, no `otadata` |
| TLS | 1.2 only; CA pinned; hostname checked |
| Stack overflow detection | FreeRTOS canary on; compiler stack protector off |
| Brownout reset | on, level 7 |

#### FW-SEC-01 (high): No secure boot, flash or NVS encryption; debug ports open

With physical access to any module (they are mounted at doors), `esptool read_flash`
over USB yields NVS in clear: the fleet `hmac_secret` (which speaks for every module,
SRV-DEV-01) and the Wi-Fi PSK. Any image can be flashed in its place. This is G2 in
`docs/iec62443_gap_analysis.md` ("documented only, by decision"). It is rated high here
because it turns one stolen or tampered module into control of every door's server
traffic, and because the project goal is that anyone can build and install modules.

Recommendation: as planned in the gap analysis (R1.x): flash encryption in release
mode with NVS encryption using the reserved `nvs_keys` partition, secure boot v2,
ROM download mode disabled or secure, USB-JTAG disabled by eFuse; per-module secrets
first (SRV-DEV-01) so one extracted key speaks for one module.

#### FW-SEC-02 (medium): No update path and no version identity

There is no OTA, A/B or rollback (G3), so a firmware CVE fix means a USB visit to
every door. In addition, the firmware version macro is the constant `"0.1.0-mvp"`
(`portunus_types.hpp:40`), so the `firmware_version` in every heartbeat is the same
for every build and the server cannot tell which doors run which image.

Recommendation: derive the version from `git describe` at build time (IDF's
`PROJECT_VER` does this) and show it on the module page; then OTA per the gap
analysis.

#### FW-SEC-03 (low): Log fingerprints are reversible

`credential_uid_to_log_id` is FNV-1a 32-bit over the raw UID, without a key
(`credential_types.h:54`). For 4-byte UIDs the whole space is 2^32, so a fingerprint
maps back to its UID by brute force in seconds, and even 7-byte UIDs collide into it.
`ACCESS DENIED — credential=...` is logged at WARN (`system_fsm.cpp:624`), so prod
serial logs carry it. The serial port is physical access only, which limits this.

Recommendation: log a keyed fingerprint (HMAC with a per-module key), or drop the
fingerprint from WARN lines.

#### FW-BLD-02 (info): Dead configuration

`CONFIG_PORTUNUS_DEFAULT_ROLE_ID` (`Kconfig.projbuild:42`, default `guest`) is read
nowhere in the firmware; the server decides roles. Remove it.

#### FW-POS-01 (info): Positive controls

- Prod TLS pins the embedded CA and checks the hostname (`grpc_client.cpp:526-536`);
  the Mozilla bundle is used only when no CA is pinned (never in prod).
- Access responses are verified against an HMAC bound to the request nonce
  (`server_comm.cpp:700-710`); a missing or wrong signature is a deny.
- Every comm failure path answers the FSM with a deny, and the FSM times out on its
  own; no path leaves a door waiting or unlocked.
- Strike readback, re-lock retry every poll, fail-secure lock on `stop()`, and a
  panicking task watchdog on the FSM task.
- No heap use for messages: Nanopb static sizes, with compile-time checks that every
  request and response fits its buffer and that the event bus subscriber budget fits.
- NVS staging buffer zeroed after load; module ID cannot be set from NVS or Kconfig.
- Layering is clean (section 1.1); clang-tidy is clean; host and component tiers pass.

## Docs drift

| Claim | Where | What the code does |
|-------|-------|--------------------|
| "a grant that arrives later is ignored, so the door never unlocks after the user was shown a deny" | `main/Kconfig.projbuild:394-396` (decision timeout help) | Only when no other read is pending (FW-LOG-01, F1) |
| Decision timeout "must exceed the worst-case server round trip: connect + clock-sync heartbeat + access request" (3 × 5 s) | same | The comm task's own budget is 4 × 5 s + queue wait (`server_comm.cpp:156-159`), above the 16 s default |
| "Mozilla CA bundle fallback: Implemented" | `docs/security.md` control table | True, but only when the CA is not pinned; prod pins (no drift, worth stating) |
| Firmware is gRPC-only | `.claude/CLAUDE.md` | Confirmed: `server_comm` calls only `grpc_client`; there is no HTTP device client |
| USB console and JTAG "stay open by decision" | `docs/iec62443_gap_analysis.md:21` | Matches the compiled config |
| `firmware_version` in heartbeats identifies the build | implied by `docs/api.md` heartbeat fields | Constant `0.1.0-mvp` (FW-SEC-02) |

## Not done in this pass

- On-hardware tests on the lovelace bench board (server down, slow server, reboot
  mid-request, secret mismatch), and the timing half of FW-LOG-01 on a real link: moved
  to Audit 04 with packet capture and network fault injection.
- The strike pin's reset-state level on the actual board and relay stage (FW-HAL-01)
  needs a multimeter or the bench.
- The dev profile was read, not built, to keep your working `sdkconfig` and `build/`
  untouched.
- `sbom:firmware:check` (CVE check against the SBOM) was not run; the IDF 5.5.6 mbedTLS
  CVEs are already on your action list.
