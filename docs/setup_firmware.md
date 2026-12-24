# Portunus — Firmware Setup (Access Module)

Build, configure, flash, and test the ESP32-S3 firmware for the Portunus access module.

---

## What the firmware does today

The firmware is built with **ESP-IDF** and uses **Kconfig** for Portunus-specific settings. Two firmware variants are supported, selected at compile time:

### ACCESS_POINT (default)

The standard door-control module. Provides:

- MFRC522 RFID credential reading over SPI
- door strike control over GPIO
- reed switch door-state sensing over GPIO
- single-LED status feedback
- WiFi station connectivity
- periodic heartbeat publishing
- access-request submission to the Portunus server
- gRPC over HTTP/2 + TLS to the server (the only transport; there is no Kconfig choice)
- HMAC-SHA256 request signing, and verification of the server's signed access decision
- a central `SystemFSM` that coordinates credential flow, access decisions, unlock timing, door-state handling, and feedback

### PROVISIONING_CONSOLE

The PEU (provisioning/enrollment unit), where an existing credential sponsors a new one, or brings back one who went inactive. No door-strike hardware required. Provides:

- MFRC522 RFID credential reading over SPI
- an optional arm button that wakes the console, starts the sponsor flow, and cancels it
- an optional touch screen (ILI9341 + XPT2046) that shows each step and lets the sponsor pick which of their doors the new card gets ([PEU door picker](peu_door_picker.md)); without it the new card gets every door the sponsor holds
- WiFi station connectivity
- a `ProvisioningFSM` that reads the sponsor's card, the credential's card and the sponsor's card again, then sends both raw UIDs to the server (`ProvisionCredential` over gRPC, with a nonce and timestamp); the server hashes them with the same `HashCardUID` the door lookup uses, and enrolls the credential (waiting for a door, which an account grants) or brings back a lapsed one
- HMAC-SHA256 request signing

---

## Current project layout

The firmware lives under `access_module/`:

```text
access_module/
├── CMakeLists.txt
├── README.md
├── partitions.csv
├── sdkconfig.defaults
├── sdkconfig.defaults.dev
├── sdkconfig.defaults.prod
├── sdkconfig.defaults.ci
├── main/
│   ├── CMakeLists.txt
│   ├── Kconfig.projbuild
│   └── main.cpp
├── nvs_config.example.csv     (copy to nvs_config.csv, gitignored)
├── components/
│   ├── portunus_clock/
│   ├── portunus_config/
│   ├── portunus_interfaces/
│   ├── portunus_nvs/
│   ├── portunus_proto/
│   └── portunus_types/
├── core/
│   ├── system_fsm/
│   └── provisioning_fsm/
├── drivers/
│   ├── access_point_gpio/
│   ├── arm_button_gpio/
│   ├── feedback_led/
│   └── reader_mfrc522/
├── services/
│   ├── event_bus/
│   ├── grpc_client/
│   ├── heartbeat_service/
│   ├── net_info/
│   ├── server_comm/
│   ├── wifi_mgr/
│   └── wifi_reconnect/
├── test/                      unit, component/integration and hardware tiers
└── scripts/
    └── clean.py
```

`main/main.cpp` is the composition root. It initializes the platform, constructs the enabled drivers and services, and starts either `SystemFSM` (ACCESS_POINT) or `ProvisioningFSM` (PROVISIONING_CONSOLE) depending on the `PORTUNUS_MODULE_TYPE` Kconfig choice.

---

## Prerequisites

### Software

You need:

- **ESP-IDF 5.x** with ESP32-S3 support
- **Python 3**
- **CMake** and **Ninja**
- **Task** — used throughout this guide for build, flash, and cert commands; see [Install Task](#install-task) below
- **OpenSSL** if you want to generate a private CA and server certs for TLS pinning
- **protobuf tooling + Nanopb** only if you change the `.proto` contract

On Debian/Ubuntu, a typical ESP-IDF host setup looks like:

```bash
sudo apt update
sudo apt install -y git wget flex bison gperf python3 python3-pip \
  python3-venv cmake ninja-build ccache libffi-dev libssl-dev \
  dfu-util libusb-1.0-0
```

### Hardware

For full end-to-end firmware testing, the currently supported hardware is:

- ESP32-S3 development board
- MFRC522 RFID reader
- door strike driven through an appropriate relay or MOSFET stage
- reed switch
- single status LED with resistor
- USB cable for flash + serial monitor

For partial bench testing, you can disable individual hardware features in `menuconfig`.

---

## Install Task

[Task](https://taskfile.dev) is the build runner used throughout this guide. All `task firmware:*` and `task certs:*` commands in this guide require it.

If you already set up the server side, Task is already installed — skip this section.

**With Go installed** (recommended — Go is also required for the server):

```bash
go install github.com/go-task/task/v3/cmd/task@latest
```

Ensure `$(go env GOPATH)/bin` is in your PATH. If you have not installed Go yet, follow the [Go install instructions in the server setup guide](setup_server.md#install-go), then run the command above.

**Without Go** (firmware-only setup):

Download and install a standalone binary from [taskfile.dev/installation](https://taskfile.dev/installation/). On Debian/Ubuntu:

```bash
sh -c "$(curl --location https://taskfile.dev/install.sh)" -- -d -b /usr/local/bin
```

Verify either way:

```bash
task --version
```

---

## Install ESP-IDF

> **Time and disk space:** The ESP-IDF clone and toolchain install downloads roughly 2–5 GB and takes 10–30 minutes depending on your connection and machine. This is normal — the toolchain includes a full cross-compiler, debugger, and Python environment for the ESP32 target. Do not interrupt the `./install.sh` step.

Install ESP-IDF using Espressif’s normal process. Example:

```bash
mkdir -p ~/esp
cd ~/esp
git clone -b v5.5.6 --recursive https://github.com/espressif/esp-idf.git
cd esp-idf
./install.sh esp32s3
. ./export.sh
```

Verify:

```bash
idf.py --version
```

You must source the ESP-IDF environment in each shell before building unless you have wrapped it in your shell profile.

---

## Clone the repo and build the default firmware

```bash
git clone https://github.com/BrandonDHaskell/Portunus.git
cd Portunus
. ~/esp/esp-idf/export.sh

task firmware:build
```

That task runs `idf.py build` from `access_module/`.

You can also build directly without Task:

```bash
cd access_module
idf.py build
```

---

## IDE setup (CLion and VS Code)

Both IDEs share the same IDE-neutral files, so neither needs hand-maintained
include paths:

| File | Purpose |
|------|---------|
| `access_module/CMakePresets.json` | `fw-dev` / `fw-prod` presets for IDE indexing. Builds go to `cmake-build-<preset>/` with their own `sdkconfig`, so they never touch `build/` or your menuconfig `sdkconfig`. |
| `access_module/test/unit/CMakePresets.json` | Unit-tier presets: `host`, `host-gcc`, `host-clang`, `host-asan`, `host-m32` (32-bit `size_t`, needs `gcc-multilib`). |
| `CMakeUserPresets.json` (gitignored) | Per-machine presets, e.g. a specific compiler install. |
| `access_module/.clangd` | Lets clangd parse Xtensa GCC compile commands. |

The Taskfile remains the canonical build. The presets exist so the IDE can index
the code and run host tests.

**Compiler note.** The firmware must be built with Espressif's Xtensa GCC from
`~/.espressif`. A newer host GCC or Clang cannot target the ESP32-S3. Host
compilers apply only to the host tests (unit tier, and the component and integration tiers via `HOST_CC`/`HOST_CXX`).

### CLion

1. **Settings > Build, Execution, Deployment > Toolchains**: add a *System*
   toolchain named `ESP-IDF`, set **Environment file** to
   `~/esp/esp-idf/export.sh`, and leave the compilers on auto-detect (CLion then
   picks up the Xtensa GCC from the sourced environment).
2. **Open** `access_module/` as a CMake project. Under **CMake**, enable the
   `fw-dev` preset and set its toolchain to `ESP-IDF`.
3. For host tests, attach `access_module/test/unit/CMakeLists.txt` as a second
   project (or open it in its own window) and enable the `host*` presets with
   your normal host toolchain.

To use a non-default host compiler, add presets that inherit `host` to a
`CMakeUserPresets.json` in `access_module/test/unit/`, for example:

```json
{
  "version": 6,
  "configurePresets": [
    {
      "name": "host-gcc16",
      "inherits": "host",
      "cacheVariables": {
        "CMAKE_C_COMPILER": "/opt/gcc/bin/gcc",
        "CMAKE_CXX_COMPILER": "/opt/gcc/bin/g++",
        "CMAKE_EXE_LINKER_FLAGS": "-Wl,-rpath,/opt/gcc/lib64"
      }
    }
  ],
  "buildPresets": [{ "name": "host-gcc16", "configurePreset": "host-gcc16" }],
  "testPresets": [{ "name": "host-gcc16", "inherits": "host", "configurePreset": "host-gcc16" }]
}
```

Then `task test:firmware:unit PRESET=host-gcc16`.

CLion has no official Go support. Open `server/` in IntelliJ IDEA Ultimate (Go
plugin) or GoLand.

### VS Code

Install the recommended extensions (`.vscode/extensions.json`). C/C++ code
intelligence comes from **clangd**, which reads `access_module/build/compile_commands.json`
(produced by any `task firmware:build*`) and the host test build directories.
CMake Tools drives the unit-tier presets. Machine-specific settings such
as the ESP-IDF extension's Python path belong in your VS Code *user* settings, not
in `.vscode/settings.json`.

---

## Configuration workflow

The implemented configuration path is **ESP-IDF menuconfig**.

Open it with:

```bash
task firmware:menuconfig
```

or:

```bash
cd access_module
idf.py menuconfig
```

All Portunus-specific settings are defined in:

```text
access_module/main/Kconfig.projbuild
```

### Dev and prod overlay builds

The root `Taskfile.yml` defines:

- `task firmware:build:dev`: `sdkconfig.defaults` + your saved hardware settings (`sdkconfig.defaults.local`) + `sdkconfig.defaults.dev`
- `task firmware:build:prod BOARD=<board>`: `sdkconfig.defaults` + the tracked board overlay `boards/<board>.defaults` + `sdkconfig.defaults.prod`, then `scripts/assert_secure_build.sh --prod` checks the compiled `build/config/sdkconfig.h` and fails if the image is not deployable (dev mode, skipped cert verification, TLS or HMAC off, CA not pinned)
- `task firmware:build:dev-signed`: the dev build plus `sdkconfig.defaults.dev-signed`, which turns HMAC signing back on. Built in `build/dev-signed` with its own `sdkconfig`, so the working `build/` and `sdkconfig` are untouched; flash it with `task firmware:flash-monitor:dev-signed`. See [Debugging against a prod server](#debugging-against-a-prod-server)
- `task firmware:build`: plain build of whatever `sdkconfig` is in the tree; refuses an insecure config unless `ALLOW_INSECURE=1`

Both profile builds delete `sdkconfig` first so the overlay always wins, after saving your per-device hardware settings (pins, polarity, module type, feature switches, timing) into `sdkconfig.defaults.local` (gitignored). No clean is needed when switching profiles.

A deployable image takes its hardware from a **tracked board overlay**, never from `sdkconfig.defaults.local`, so every door's image can be rebuilt from git. The boards are the files in `access_module/boards/` (`bench-acu` and `bench-peu` are the bench wiring). For a new board, set it up with `task firmware:menuconfig`, then `task firmware:board:save NAME=<board>` writes `boards/<board>.defaults` from your saved settings: review it, commit it, and build with `task firmware:build:prod BOARD=<board>`. CI compiles every tracked board with the prod profile.

The overlay files (`sdkconfig.defaults`, `.dev`, `.dev-signed`, `.prod`, `.ci`) are committed in `access_module/`. None of them, and no build, contains a secret: device identity and secrets live in NVS (next section).

### Debugging against a prod server

A prod-profile server (`PORTUNUS_ENV=prod`) rejects unsigned device requests, so a plain dev image never shows up there (`missing_signature`), and a prod image logs only warnings. To watch a module's INFO logs against such a server, build the signed dev image:

```bash
task firmware:build:dev-signed
task firmware:flash-monitor:dev-signed
```

The module signs with the `hmac_secret` in its NVS, so NVS must already point at that server and hold its secret (`task firmware:nvs:gen` and `task firmware:nvs:flash`). Its module ID does not change, so a commissioned module stays commissioned.

This image is for the bench only. Like every dev image it accepts any server certificate and logs an insecure-build warning at boot. Put the module back on a deployable image with `task firmware:build:prod BOARD=<board>` and `task firmware:flash-monitor`.

### Device configuration and secrets (NVS)

WiFi credentials, server host, gRPC port and HMAC secret are read at boot from the `portunus` NVS namespace, not from Kconfig. Building or flashing the app does **not** change them.

The **module ID** is not configured anywhere: the firmware derives it at boot from its variant and the chip's factory base MAC (eFuse), as `ac-` (ACCESS_POINT) or `pm-` (PROVISIONING_CONSOLE, the PEU) plus the first twelve lowercase hex digits of SHA-256 over `{prefix}|{mac_hex}`, for example `ac-6d0f1c73aba8`. It is unique per chip and variant, survives reflashing with the same variant and NVS rewrites, and changes when the board is replaced or flashed as the other variant, which is what the server's permanent module records rely on (a revoked chip stays revoked; replacement hardware is a new module). The prefix tells the server, and the admin reading the module list, what the module does. The boot log prints it (`Module ID: ac-…`), and with the board connected `task firmware:module-id` prints the ID for each variant. The server commissions only IDs of this form. See [Building your own module](#building-your-own-module). A `module_id` key left in NVS by older provisioning is ignored with a warning.

```bash
cd access_module
cp nvs_config.example.csv nvs_config.csv   # gitignored; fill in real values
cd ..
task firmware:nvs:gen      # nvs_config.csv -> access_module/build/nvs.bin
task firmware:nvs:flash    # writes it to the nvs partition (offset from partitions.csv)
```

| NVS key | Type | Meaning |
|---|---|---|
| `wifi_ssid`, `wifi_psk` | string | WiFi network |
| `server_host` | string | Server LAN IP or name; must be covered by the server cert's SAN |
| `grpc_port` | u16 | Server gRPC port (default deployment: 50051) |
| `hmac_secret` | string | Same value as the server's `PORTUNUS_HMAC_SECRET` |

A prod image halts at boot if NVS is missing. Only a dev image falls back to the `CONFIG_PORTUNUS_DEV_*` values under **Development / NVS fallback**. `nvs.bin` and `nvs_config.csv` hold the secret in plain text: keep them off shared drives, and never print or hex-dump them. To check a module's secret against the server's, compare SHA-256 fingerprints.

---

## Portunus configuration menus currently implemented

The current Kconfig menus are:

- **Module Variant**
- **Feature Toggles**
- **Security Configuration**
- **Transport Configuration**
- **Network Configuration**
- **Task Configuration**
- **SPI Pin Assignments (MFRC522)**
- **Door Hardware Pin Assignments**
- **Door Configuration**
- **Timing Configuration**
- **Event Bus Configuration**

### Module Variant

The top-level variant choice selects which firmware role this module performs. Set this before configuring anything else.

| Option | Value | Notes |
|---|---|---|
| `PORTUNUS_MODULE_TYPE_ACCESS_POINT` | choice | Default — standard door-control module using `SystemFSM` |
| `PORTUNUS_MODULE_TYPE_PROVISIONING_CONSOLE` | choice | The PEU, running the sponsor flow in `ProvisioningFSM` |

When `PORTUNUS_MODULE_TYPE_PROVISIONING_CONSOLE` is selected, a **PEU Settings** submenu becomes visible:

| Option | Type | Default | Description |
|---|---|---|---|
| `PORTUNUS_PROVISION_TIMEOUT_MS` | int | `30000` | How long (ms) the console waits for the server's answer to a capture (or for the sponsor's door list) before showing the error pattern and returning to Idle (or Armed without an arm button). Range: 5000 to 120000. |
| `PORTUNUS_PICKER_TIMEOUT_MS` | int | `60000` | How long (ms) the door picker waits for the sponsor; each tap starts the wait again. Range: 10000 to 300000. |
| `PORTUNUS_ENABLE_DISPLAY` | bool | `n` | A screen and touch panel are wired (door picker). Its pins, orientation and touch calibration are in the same menu; see [PEU door picker](peu_door_picker.md). |

The arm button (`PORTUNUS_ENABLE_ARM_BUTTON` and its pin and idle/arm timeouts) is configured in the same menu tree. The console needs no operator identity or role: the server checks the sponsor and copies the sponsor's doors to the new card.

### Feature Toggles

These currently control which firmware subsystems are enabled:

- `PORTUNUS_ENABLE_MFRC522`
- `PORTUNUS_ENABLE_HEARTBEAT`
- `PORTUNUS_ENABLE_WIFI`
- `PORTUNUS_ENABLE_DOOR_STRIKE`
- `PORTUNUS_ENABLE_REED_SWITCH`
- `PORTUNUS_ENABLE_LED`

This matters at build time because `main/CMakeLists.txt` conditionally pulls in the matching drivers and services based on these toggles.

### Security Configuration

The current security-related options include:

- `PORTUNUS_USE_TLS`
- `PORTUNUS_TLS_SKIP_VERIFY`
- `PORTUNUS_TLS_USE_CUSTOM_CA`
- `PORTUNUS_HMAC_ENABLED`

Current behavior:

- TLS is supported today.
- You can pin to a custom CA cert embedded in the firmware (the prod profile requires it).
- You can fall back to the ESP-IDF Mozilla CA bundle when not using a custom CA.
- HMAC signing is implemented today. The secret itself is the `hmac_secret` NVS key, not a Kconfig option.

### Transport Configuration

There is no transport option: the firmware always talks gRPC over TLS (`services/grpc_client`). The server still accepts the HTTP/1.1 + protobuf device path, but current firmware does not use it. The server host and gRPC port come from NVS.

### Network Configuration

The network menu holds timing only:

- `PORTUNUS_WIFI_CONNECT_TIMEOUT_MS`
- `PORTUNUS_WIFI_RECONNECT_INTERVAL_MS`
- `PORTUNUS_SERVER_REQUEST_TIMEOUT_MS`
- `PORTUNUS_SERVER_RECONNECT_MIN_MS`, `PORTUNUS_SERVER_RECONNECT_MAX_MS`

WiFi credentials, server host and port are NVS keys (the module ID comes from the chip) (see [Device configuration and secrets](#device-configuration-and-secrets-nvs)).

### Hardware and timing configuration

The current Kconfig file also exposes:

- MFRC522 SPI pin selection
- door strike pin + active-low option
- reed switch pin + normally-closed option
- LED pin
- unlock hold duration
- reed debounce duration
- FSM poll interval
- heartbeat interval
- RFID poll interval
- card re-read delay
- event bus timeout/depth/subscriber limits

---

## Wiring reference

These are the default GPIO assignments from `main/Kconfig.projbuild`; change them in `menuconfig`.

### MFRC522

| MFRC522 Pin | Default ESP32-S3 GPIO |
|---|---:|
| MOSI | 15 |
| MISO | 16 |
| SCLK | 17 |
| SDA / CS | 18 |
| RST | 4 |

### Door hardware and LED

| Function | Default ESP32-S3 GPIO |
|---|---:|
| Door strike | 5 |
| Reed switch | 6 |
| Status LED | 7 |
| Arm button (PEU only) | 8 |

Default polarities: the strike is active-high (`PORTUNUS_DOOR_STRIKE_ACTIVE_LOW=n`), the reed switch is normally open (`PORTUNUS_REED_SWITCH_NC=n`), the LED is active-high, and the arm button is active-low with the internal pull-up (`PORTUNUS_ARM_BUTTON_ACTIVE_LOW=y`).

**Strike wiring must hold the door locked on its own.** The firmware drives the strike pin to its locked level first thing at boot and holds the pad there across resets, but between power-on and that first instruction the pin is in its reset state, with no pull. Fit an external resistor that pulls the relay or MOSFET input to the locked level: a pull-down for an active-high strike, a pull-up for an active-low one (`PORTUNUS_DOOR_STRIKE_ACTIVE_LOW=y`). Without it, an active-low strike can open while the module powers up.

### PEU screen and touch panel (door picker)

The ILI9341 screen and XPT2046 touch controller share the MFRC522's SPI bus, each with its own chip select. Only a PEU image with `PORTUNUS_ENABLE_DISPLAY=y` uses them.

| Function | Default ESP32-S3 GPIO |
|---|---:|
| SCK, MOSI, MISO (screen SCK/SDI, touch T_CLK/T_DIN/T_DO) | 17, 15, 16 (shared) |
| Screen CS | 9 |
| Screen DC | 10 |
| Screen RESET | 11 |
| Screen backlight (LED) | 12 |
| Touch T_CS | 13 |
| Touch T_IRQ | 14 |

Leave the screen's SDO unconnected. On a board that also runs the access control image, fit 10k pull-ups from screen CS and T_CS to 3.3 V. Full wiring and the reasons: [PEU door picker](peu_door_picker.md#hardware).

### Pins to avoid

**Keep every pin off GPIO 33 to 37 on octal-PSRAM modules.** On an ESP32-S3 with octal PSRAM (an `R8` part such as the WROOM-1 N8R8 or N16R8, common on devkits) those pins are wired to the PSRAM chip and are not available, even when the firmware does not enable PSRAM.

---

## TLS certificate setup

The current repo supports LAN TLS pinning with a private CA.

Generate certificates from the repo root:

```bash
task certs:generate -- --ip 192.168.1.100 --san DNS:localhost --san IP:127.0.0.1
```

That script:

- creates `certs/ca.pem`
- creates `certs/server.pem` and `certs/server.key`
- copies the CA certificate into:

```text
access_module/certs/ca_cert.pem
```

When `PORTUNUS_TLS_USE_CUSTOM_CA=y`, `services/server_comm/CMakeLists.txt` embeds that PEM into the firmware image at build time. If the file is missing, the build fails with a clear error.

### Current TLS modes

The implemented TLS modes are:

1. **Custom CA pinning**
   - recommended for private LAN deployments
   - requires `access_module/certs/ca_cert.pem`

2. **Public CA bundle**
   - uses the ESP-IDF certificate bundle
   - appropriate when the server uses a publicly trusted certificate

3. **Skip verify**
   - implemented for development only
   - insecure
   - should not be used outside of temporary local testing

---

## HMAC shared secret setup

The firmware can sign outgoing requests with HMAC-SHA256.

Generate a shared secret:

```bash
openssl rand -hex 32
```

Set that same value in:

- the module's NVS as `hmac_secret` (`nvs_config.csv`, then `task firmware:nvs:gen` and `task firmware:nvs:flash`)
- the server environment as `PORTUNUS_HMAC_SECRET`

A mismatch shows up as gRPC `Unauthenticated` on the module and as a device auth failure on the server's admin health page. Compare SHA-256 fingerprints of the two values; never print them.

Current-state caveat: the secret is stored in the NVS partition in flash. Unless flash encryption is enabled, anyone with physical access to the module can read it.

---

## Flashing and monitoring

From the repo root:

```bash
task firmware:flash
task firmware:monitor
task firmware:flash-monitor
```

Or directly:

```bash
cd access_module
idf.py flash
idf.py monitor
idf.py flash monitor
```

### Finding your serial port

When the ESP32-S3 is connected over USB, it appears as a serial device. To find the right port:

```bash
ls /dev/ttyACM* /dev/ttyUSB* 2>/dev/null
```

ESP32-S3 boards typically show up as `/dev/ttyACM0` (USB CDC) or `/dev/ttyUSB0` (USB-to-UART bridge), depending on the board. If you see multiple entries, unplug the board, run the command again to see what disappears, then reconnect.

You can also check `dmesg` immediately after plugging in:

```bash
dmesg | tail -5
```

Look for a line like `usb ... cp210x converter now attached to ttyUSB0` or `cdc_acm ... ttyACM0`.

To specify the port explicitly:

```bash
idf.py -p /dev/ttyACM0 flash monitor
```

### Serial port permissions

On Debian-based systems, your user needs to be in the `dialout` group to access serial ports without `sudo`:

```bash
sudo usermod -a -G dialout $USER
```

Log out and back in for the group change to take effect. If the port still shows "Permission denied", verify with:

```bash
groups $USER
```

Confirm `dialout` appears in the output.

---

## First-boot expectations

On a healthy build with WiFi enabled, the common startup sequence is:

1. NVS initializes
2. WiFi starts
3. the event bus initializes
4. enabled drivers are constructed
5. the active FSM initializes and starts
6. heartbeat service starts if enabled
7. server communication starts if WiFi is enabled

### ACCESS_POINT runtime behavior

- credential reads publish `EVENT_CREDENTIAL_READ`
- `server_comm` subscribes to `EVENT_CREDENTIAL_READ` and forwards access requests to the server
- `server_comm` forwards heartbeat messages to the server
- the server response publishes `EVENT_ACCESS_GRANTED` or `EVENT_ACCESS_DENIED`
- `SystemFSM` unlocks or denies locally and drives the LED feedback path

### PROVISIONING_CONSOLE runtime behavior

States: `SLEEP`, `IDLE`, `ARMED` (waiting for the sponsor), `LOAD_DOORS` and `SELECT_DOORS` (door picker only), `AWAIT_NEW_CARD`, `AWAIT_CONFIRM`, `CAPTURE_SEND`, `RESULT` (see `core/provisioning_fsm/include/provisioning_fsm.hpp`).

- the arm button wakes the console from `SLEEP` to `IDLE`, and a press in `IDLE` starts the flow (`ARMED`); a press in any waiting step cancels it
- the sponsor scans (`AWAIT_NEW_CARD`), the new card scans (`AWAIT_CONFIRM`; the sponsor's own card is ignored here), and the sponsor scans again to confirm, which publishes `EVENT_PROVISION_REQUEST` with both raw UIDs and moves to `CAPTURE_SEND`. Any other card at the confirm step cancels, with the cancelled pattern
- with a door picker, the sponsor's first scan publishes `EVENT_SPONSOR_DOORS_REQUEST` instead (`LOAD_DOORS`); `server_comm` calls `ListSponsorDoors`, checks the server's signature on the list, stores it in `door_list` and answers `EVENT_SPONSOR_DOORS_RESULT`. The sponsor ticks doors (`SELECT_DOORS`, taps arrive as `EVENT_TOUCH_TAP`) and presses Next, and the flow goes on to `AWAIT_NEW_CARD`; the request then carries the ticked rows and the list's digest. A picker step that times out, or Cancel, ends the flow
- each waiting step times out after `PORTUNUS_ARM_TIMEOUT_MS` and forgets the cards it read
- `server_comm` syncs the clock if needed (the request must carry `requested_at`), sends a `ProvisionCredential` gRPC call and publishes `EVENT_PROVISION_SUCCESS` (enrolled; reactivated only from an older server) or `EVENT_PROVISION_FAILED`. gRPC `NOT_FOUND`, the server's answer for a module it does not know, is reported as not commissioned rather than a comm error
- the FSM shows the result (`RESULT`), then returns to `IDLE`; with no answer within `PORTUNUS_PROVISION_TIMEOUT_MS` it shows the error pattern instead
- without an arm button (`PORTUNUS_ENABLE_ARM_BUTTON=n`) the console boots straight into `ARMED`, returns there after every result or timeout, and only timeouts cancel

Feedback, by `feedback_type_t` (the LED driver's patterns; a builder's own `IFeedback` may show them any way):

| Step | Feedback |
|---|---|
| Waiting for the sponsor | `PEU_ARMED_CAPTURE` |
| Fetching the sponsor's doors (door picker) | `CARD_READ` |
| Picking doors (door picker) | `PEU_AWAIT_NEW_CARD` |
| Waiting for the new card | `PEU_AWAIT_NEW_CARD` |
| Waiting for the sponsor to confirm | `PEU_AWAIT_CONFIRM` |
| Sending | `CARD_READ` |
| Enrolled (or reactivated, from an older server) | `PEU_RESULT_SUCCESS` |
| Card already in use | `PEU_RESULT_DUPLICATE` |
| Sponsor not active, credential needs an account, PEU not commissioned, sponsor holds no doors, or refused | `PEU_RESULT_UNAUTHORIZED` |
| Cancelled at the confirm step or in the picker | `PEU_RESULT_CANCELLED` |
| No answer, a transport error, or the sponsor's doors changed after the picker | `PEU_RESULT_ERROR` |

---

## Current transport behavior

`server_comm` subscribes to events, encodes protobuf messages with Nanopb, and sends them to the server over gRPC (HTTP/2 + TLS, `services/grpc_client`), then republishes the decision or result as events. Which events it subscribes to depends on the compiled variant:

| Variant | Event subscription | gRPC call |
|---|---|---|
| ACCESS_POINT | `EVENT_CREDENTIAL_READ` | `RequestAccess` |
| PROVISIONING_CONSOLE | `EVENT_PROVISION_REQUEST`, `EVENT_SPONSOR_DOORS_REQUEST` | `ProvisionCredential`, `ListSponsorDoors` (door picker) |

Both variants also send `SendHeartbeat` when `PORTUNUS_ENABLE_HEARTBEAT=y`; the heartbeat response also sets the module clock. The server must run its gRPC listener (`PORTUNUS_GRPC_ADDR`) with TLS. The server's HTTP/1.1 device endpoints still exist for other clients, but current firmware does not use them.

---

## Protobuf regeneration

You only need protobuf tooling if you change the shared `.proto` file.

Current task commands:

```bash
task proto:gen
task proto:gen:go
task proto:gen:nanopb
```

The generator is `scripts/proto_gen.py` at the repo root; the tasks above call it.

For day-to-day firmware building, you do **not** need to regenerate protobuf files unless the contract changed.

---

## What is not fully represented as a finished firmware workflow yet

To keep this guide aligned with the current repo state, the following should be treated as **not yet fully wired into a committed firmware setup flow**:

- a completed secure-boot workflow in the firmware setup process
- a completed flash-encryption workflow in the firmware setup process
- encrypted NVS for the HMAC secret and WiFi credentials (they are stored unencrypted today)
- over-the-air updates (the partition table has a single factory app)

See the roadmap in [IEC 62443 gap analysis](iec62443_gap_analysis.md).

Those may exist as design intent elsewhere, but they are not part of the current, ready-to-run firmware setup path in this snapshot.

---

## Building your own module

A Portunus module does not have to be this firmware or this hardware. A door reader with a speaker instead of an LED, a laser cutter interlock, or a locker controller can all join a Portunus server, as long as it behaves as one of the two module types and speaks the protocol:

- **An access control unit (`ac`)** sends heartbeats and access requests and acts on the server's signed grant or deny.
- **A PEU (`pm`)** sends heartbeats and provisioning requests to enroll cards.

What a module must implement:

1. **Its ID.** Take a 48-bit identifier unique to the hardware (the factory MAC by default) as twelve lowercase hex digits, and report `{prefix}-` plus the first twelve hex digits of `SHA-256("{prefix}|{mac_hex}")`, where the prefix is `ac` or `pm`. Check your derivation against `proto/testdata/module_id_vectors.txt`.
2. **The wire contract** in `proto/portunus/v1/portunus.proto`, over gRPC with TLS, pinning the server's CA (see [TLS certificate setup](#tls-certificate-setup)).
3. **Request signing.** Sign each request's projection with HMAC-SHA256 under the shared secret (access and provision requests also carry a fresh 16-byte nonce and `requested_at`, which the server checks for replays), and verify the server's signature on access decisions before acting on them. `proto/testdata/hmac_vectors.txt` holds every projection with its expected signature.
4. **Fail closed.** No verified grant means no unlock: a timeout, a bad signature or a lost connection is a deny. Act only on the answer to the card read you are waiting on: once a read times out, or a newer read replaces it, ignore any decision that arrives for it, or a late grant for one card opens the door for the next. The reference firmware numbers each read and carries the number from the read to its decision (`read_seq`).

The firmware in `access_module/` is the reference implementation: hardware sits behind the `I*` interfaces in `components/portunus_interfaces`, so a different reader, lock or feedback device is a new driver, not a new FSM.

## Recommended current workflow

For the current repo state, the most accurate firmware workflow is:

1. install and source ESP-IDF
2. run `task firmware:menuconfig` and, under **Module Variant**, select ACCESS_POINT or PROVISIONING_CONSOLE; set pins and hardware toggles as needed
3. for a prod image, create the private CA once with `task certs:generate -- --ip <SERVER_IP>` (it pins `access_module/certs/ca_cert.pem` into the firmware)
4. build with an explicit profile: `task firmware:build:prod BOARD=<board>` or `task firmware:build:dev` (never rely on the current `sdkconfig`)
5. write the device config: copy `nvs_config.example.csv` to `nvs_config.csv`, fill in WiFi, `server_host`, `grpc_port` and `hmac_secret`, then `task firmware:nvs:gen` and `task firmware:nvs:flash` (see [Device configuration and secrets](#device-configuration-and-secrets-nvs))
6. flash with `task firmware:flash-monitor`
7. **commission the module on the server**: its first heartbeat makes it appear as *discovered* under its `ac-…` or `pm-…` ID (printed in the boot log); commission it onto its door from the admin UI or the API. Until then it gets `unknown_module`. See [Register an access module](setup_server.md#register-an-access-module)
8. verify on the serial monitor that the gRPC connection, heartbeats and access requests succeed

---

## Related docs

- `access_module/README.md` — firmware architecture and runtime overview
- `docs/api.md` — current server endpoints and request/response behavior
- `docs/security.md` — current security model and limitations
- `proto/README.md` — shared protobuf contract used by the firmware and server