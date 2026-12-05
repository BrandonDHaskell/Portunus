# Portunus — Troubleshooting

Common problems and their fixes, organized by area. Jump to the relevant section or search for the error message you're seeing.

- [Server setup](#server-setup)
- [Firmware build](#firmware-build)
- [Flashing](#flashing)
- [WiFi and connectivity](#wifi-and-connectivity)
- [Authentication and security](#authentication-and-security)
- [Access decisions](#access-decisions)
- [Admin UI and API](#admin-ui-and-api)
- [gRPC](#grpc)

---

## Server setup

### `go: command not found` after install

The Go binary is at `/usr/local/go/bin/go`. Your shell profile does not have it on the PATH yet.

```bash
export PATH=$PATH:/usr/local/go/bin
```

Add that line to `~/.bashrc` or `~/.profile` for persistence, then open a new terminal or run `source ~/.bashrc`.

---

### `task: command not found`

Task installs to `$(go env GOPATH)/bin` (usually `~/go/bin`). Add it to your PATH:

```bash
export PATH=$PATH:$(go env GOPATH)/bin
```

Then verify with `task --version`.

---

### Server refuses to start with `PORTUNUS_CREDENTIAL_HASH_SECRET` error

In `prod` mode, `PORTUNUS_CREDENTIAL_HASH_SECRET` is required. The server will not start without it. Generate one and export it:

```bash
export PORTUNUS_CREDENTIAL_HASH_SECRET=$(openssl rand -hex 32)
```

This variable is server-only and does not need to match anything in the firmware.

---

### `database is locked` errors

Should not occur during normal operation because all writes are serialized through a single goroutine. If you see this, another process (e.g. a `sqlite3` CLI session) is holding a lock on the database file. Close the external connection and the error will clear.

---

### Server starts but immediately exits with a migration error

A migration failed to apply. Check the full error output — it will name the failing migration and include the SQLite error. If the database file is new and the migration is failing on first run, delete the database file and let the server recreate it:

```bash
rm ./data/portunus.db
```

Do not do this on a database with live data.

If the error says the **database schema has migrations this server does not know**, the database was migrated by a newer server: this binary is a downgrade, or `PORTUNUS_DB_PATH` points at the wrong file. The server refuses to start rather than run against a schema it does not understand. Run a server at least as new as the one that migrated the database, or restore the pre-deploy snapshot together with the old binary (`task deploy:server:rollback RESTORE_DB=1`).

---

## Firmware build

### `idf.py: command not found`

The ESP-IDF environment has not been sourced in this shell. Source it before running any `idf.py` or `task firmware:*` command:

```bash
. ~/esp/esp-idf/export.sh
```

If you installed ESP-IDF to a different path, adjust accordingly. You must repeat this in every new terminal session unless you added it to your shell profile.

---

### Build fails: `access_module/certs/ca_cert.pem` not found

`PORTUNUS_TLS_USE_CUSTOM_CA` is enabled but the CA certificate has not been generated yet. From the repo root:

```bash
task certs:generate -- --ip <SERVER_IP>
```

That script creates `certs/ca.pem` and copies it to `access_module/certs/ca_cert.pem` automatically. Rebuild after generating.

---

### `task firmware:build:prod` fails: `... is NOT a deployable image`

`scripts/assert_secure_build.sh` found an insecure setting in the compiled `build/config/sdkconfig.h` (it lists which: dev mode, skipped cert verification, TLS or HMAC off, CA not pinned). The usual cause is a security setting in the board overlay `access_module/boards/<board>.defaults` (a prod build reads that, not `sdkconfig.defaults.local`). Remove the offending line there and rebuild. The prod overlay sets every security option, so none of them belongs in a board overlay.

---

### Build fails with an ESP-IDF version error

The firmware targets ESP-IDF 5.x. Check your installed version:

```bash
idf.py --version
```

If you have an older version, update ESP-IDF:

```bash
cd ~/esp/esp-idf
git fetch
git checkout v5.5.6    # version pinned in CI (.github/workflows/ci.yml)
git submodule update --init --recursive
./install.sh esp32s3
. ./export.sh
```

---

### Nanopb or protobuf errors during build

The generated protobuf files are committed to the repo. You should not need to regenerate them unless you changed `proto/portunus/v1/portunus.proto`. If the build fails on protobuf-related files, ensure you have not accidentally modified the generated stubs. Reset them with:

```bash
git checkout -- access_module/components/portunus_proto/
```

---

## Flashing

### No serial port found (`/dev/ttyACM*` or `/dev/ttyUSB*` missing)

The board is not detected. Try:

1. Use a different USB cable — many cables are charge-only and carry no data.
2. Try a different USB port on your machine.
3. Confirm the board has power (check for any onboard LED).
4. Run `dmesg | tail -10` immediately after plugging in and look for a USB device attachment message.

---

### `Permission denied` on the serial port

Your user is not in the `dialout` group:

```bash
sudo usermod -a -G dialout $USER
```

Log out and back in. Verify the group is active:

```bash
groups $USER
```

`dialout` must appear in the output before you retry.

---

### Flash fails: `A fatal error occurred: Failed to connect to ESP32-S3`

The board is not entering the bootloader. Try:

1. Hold the **BOOT** button on the board, press **RESET**, then release **BOOT**. This forces bootloader mode on most ESP32-S3 dev boards.
2. Specify the port explicitly if `idf.py flash` is picking the wrong device:
   ```bash
   idf.py -p /dev/ttyACM0 flash
   ```
3. Lower the flash baud rate if you have a marginal USB connection:
   ```bash
   idf.py -p /dev/ttyACM0 -b 115200 flash
   ```

---

### Monitor shows garbled output

The serial monitor baud rate does not match the firmware. The ESP-IDF monitor default matches the firmware's configured `CONFIG_ESP_CONSOLE_UART_BAUDRATE` (typically 115200). If you changed this in `menuconfig`, pass the baud rate explicitly:

```bash
idf.py -p /dev/ttyACM0 -b 115200 monitor
```

---

## WiFi and connectivity

### ESP32 does not connect to WiFi

1. Confirm the `wifi_ssid` and `wifi_psk` keys in the module's NVS config (`access_module/nvs_config.csv`, written with `task firmware:nvs:gen` and `task firmware:nvs:flash`). Passwords are case-sensitive. A dev image with no NVS config uses `CONFIG_PORTUNUS_DEV_WIFI_SSID` and `CONFIG_PORTUNUS_DEV_WIFI_PSK` instead.
2. The ESP32-S3 supports 2.4 GHz WiFi only — it will not connect to a 5 GHz-only network.
3. Check the monitor output for a specific WiFi error code. A `WIFI_REASON_AUTH_FAIL` means a wrong password; `WIFI_REASON_NO_AP_FOUND` means the SSID is not visible from the board's location.

---

### ESP32 is on WiFi but cannot reach the server

1. Confirm the NVS `server_host` is the server's LAN IP address (not `localhost` or `127.0.0.1`) and `grpc_port` matches the server's `PORTUNUS_GRPC_ADDR` (default `50051`). The module only connects over gRPC with TLS, so the server must have `PORTUNUS_GRPC_ADDR` and its TLS cert and key set.
2. Verify the server listens on all interfaces. A bind address of `:50051` listens on all interfaces; `127.0.0.1:50051` listens on loopback only (unreachable from the ESP32).
3. Check whether a firewall is blocking the gRPC port from the module's network: `sudo nft list ruleset` (see [Firewall: one conduit per port](setup_server.md#firewall-one-conduit-per-port)).
4. The server does not log TLS handshake or firewall failures for modules; the reason appears on the module's serial monitor.
5. Ping the server from another device on the same LAN to confirm basic reachability.

---

### Heartbeat shows `"known": false`

The module has reached the server but is not commissioned (it is listed as `discovered`), or it was revoked, which is permanent. In production mode, commission it before it can receive access decisions:

```bash
curl -s -b /tmp/portunus-cookies.txt \
  -X POST https://localhost:8443/admin/v1/modules/<your-module-id>/commission \
  --cacert certs/ca.pem \
  -H "Content-Type: application/json" \
  -d '{"door_id": "door_main", "display_name": "Main entrance"}' | jq .
```

A revoked module cannot be commissioned again. Its ID comes from its chip and its firmware variant, so a revoked board stays revoked while it runs the same variant; replacement hardware arrives with its own ID. A module whose ID is not `ac-` or `pm-` plus twelve hex digits runs older firmware that used a configured ID: update its firmware (`invalid_module_id`). `module_type_mismatch` means the type sent disagrees with the ID's prefix (`ac-` is an access control unit, `pm-` a PEU): leave the type out, the ID already says it.

See [Register an access module](setup_server.md#register-an-access-module). In dev mode, `ac-000000000001` is registered automatically on startup.

---

## Authentication and security

### `missing_signature` / HTTP 401 on device requests

The server has `PORTUNUS_HMAC_SECRET` set but the device request is missing or has an invalid `X-Portunus-Sig` header. Check:

1. The firmware was built with `task firmware:build:prod` (which requires `PORTUNUS_HMAC_ENABLED`), or `task firmware:build:dev-signed` for bench debugging. A plain `firmware:build:dev` image does not sign its requests.
2. The module's NVS `hmac_secret` exactly matches `PORTUNUS_HMAC_SECRET` on the server, including case and with no leading or trailing whitespace. Compare SHA-256 fingerprints of the two values rather than printing them.
3. NVS was rewritten after the last secret change (`task firmware:nvs:gen` + `task firmware:nvs:flash`). Flashing the app alone does not update it.

---

### TLS connection fails / `mbedtls` errors in the monitor

1. **Custom CA mismatch**: the CA cert embedded in the firmware does not match the CA that signed the server's certificate. If `certs/ca.pem` is still the CA the server cert came from, rebuild and reflash the firmware so `access_module/certs/ca_cert.pem` is embedded again. If the server cert was signed by a different CA, reissue it from the CA the modules pin (`task certs:generate -- --sign-only --ip <SERVER_IP>`) rather than rotating the CA, which would mean reflashing every module.

2. **IP address mismatch**: the server certificate was generated with a different IP than the one the firmware is connecting to. The server cert's SAN must cover the module's NVS `server_host`. Reissue with `task certs:generate -- --sign-only --ip <IP>` (add `--san` entries for other addresses); no reflash is needed.

3. **Using skip-verify in production** — `PORTUNUS_TLS_SKIP_VERIFY=y` disables certificate validation. This is only for temporary development testing. Set it to `n` for any real deployment.

---

### Admin API returns HTTP 403 on every request after login

The bootstrap admin account has `must_change_pw` set. The server blocks all admin operations until the password is changed. Change it via the web UI or API:

```
http://localhost:8080/admin/ui/change-password   # dev
https://<server>:8443/admin/ui/change-password   # production
```

See [Change the bootstrap password](setup_server.md#change-the-bootstrap-password).

---

## Access decisions

### All credential taps return `denied`

Work through these in order:

1. The module is not commissioned — check `"known"` in the heartbeat response (see [Heartbeat shows `"known": false`](#heartbeat-shows-known-false)).
2. The card is not enrolled (`credential_not_found`): enroll it with `POST /admin/v1/credentials` or in the admin UI under **Credentials → + Enroll Card**.
3. The credential has no door at all yet (`credential_created`): grant it one with `POST /admin/v1/doors/{door_id}/grants` or in the admin UI (**Credentials → Waiting for a door**). There is no approval step.
4. The credential has no grant for this module's door (`credential_not_authorized`): add one the same way. A PEU (`module_not_access_point`), a module with no door (`module_unassigned`) or a retired door (`door_retired`) never grants.
5. The grant's schedule does not cover now (`outside_schedule`), or applies with no day on (`schedule_empty`): check **Schedule** on the grant, and that `PORTUNUS_TIMEZONE` is the site's zone (the server logs it at startup).
6. The credential is inactive (its hard expiry or inactivity limit passed: `credential_inactive`) or archived, or the authorization was revoked or has expired: the `reason` in the access response names which. An inactive credential is brought back with **Reactivate** on its page (or `POST /admin/v1/credentials/{credential_id}/reactivate`); after a hard expiry choose a new expiry or no expiry. An archived credential is brought back with **Restore** (`POST /admin/v1/credentials/{credential_id}/restore`, admin only), which gives back the doors its archiving revoked. Neither can be given new doors until then.
7. The credential-hash secret changed after the card was enrolled: every stored hash then stops matching, and the card must be enrolled again.
8. While debugging setup only, `PORTUNUS_ALLOW_ALL=true` grants everything; it bypasses credential matching, so a pass with it proves nothing about real access control.

---

### The PEU refuses every sponsor (`SPONSOR_NOT_ACTIVE`)

Only an `active` credential can sponsor at a PEU, and a credential becomes active at its first successful scan at a door. On a new database no credential is active yet, so the first sponsor has to come from the console:

1. Enroll the card in the web UI (**Credentials**, then **+ Enroll Card**).
2. Grant it a door on its page. It is now `pending_permission_assignment`.
3. Press **Activate** on its page (or `POST /admin/v1/credentials/{credential_id}/activate`; needs `credential.activate`, held by admin and operator).

The credential can sponsor at once. A scan at its door would also activate it. The PEU shows `PEU_RESULT_UNAUTHORIZED` for this refusal; the server's audit log names it (`credential.sponsor_enroll` with `sponsor_not_active`).

### `unknown_module` in access responses

The module (identified by its chip-derived `ac-…` ID) is not commissioned, or was revoked. This is the same root cause as `"known": false` — see [Heartbeat shows `"known": false`](#heartbeat-shows-known-false).

---

### Door unlocks but re-locks immediately

The reed switch is reporting that the door is already closed. Check:

1. `PORTUNUS_ENABLE_REED_SWITCH` — if enabled, the firmware re-locks as soon as it sees the door close.
2. The reed switch wiring and the `PORTUNUS_REED_SWITCH_NC` setting in `menuconfig`: an inverted configuration makes the door appear perpetually closed.
3. Disable the reed switch in `menuconfig` for bench testing without a physical door.

---

## Admin UI and API

### Admin UI is unreachable at `/admin/ui/`

1. Confirm the server is running and listening on the expected address/port.
2. In the `local` profile the address is `http://localhost:8080/admin/ui/` without a certificate, or `https://localhost:8080/admin/ui/` with one (as in [Getting started](getting_started.md)).
3. In production with TLS the address is `https://<server-ip>:8443/admin/ui/`. Your browser will warn about the self-signed certificate — use `--cacert certs/ca.pem` with curl, or import `certs/ca.pem` into your browser's trust store.

---

### Locked out of the admin console

If another admin can sign in, they reset your password from your account's page (**Reset password**, needs `admin_user.reset_password`). If no admin can, stop the server and run `portunus-server admin reset-password` on the server host; see [Recover a locked-out account](setup_server.md#recover-a-locked-out-account). Add `--enable` if the account was archived or has expired.

If the command says the schema is not current, the binary was upgraded but the server has not started since: start it once to apply the migrations, then retry.

---

### Session cookie not sent / admin requests return `401 Unauthorized`

The session expires after 8 hours. Log in again:

```bash
curl -s -c /tmp/portunus-cookies.txt \
  -X POST https://localhost:8443/admin/v1/login \
  --cacert certs/ca.pem \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "<your-password>"}' | jq .
```

When using curl, pass `-b /tmp/portunus-cookies.txt` on every subsequent admin request to include the cookie.

---

## gRPC

### gRPC not working / connection refused on port 50051

gRPC is disabled by default. Enable it by setting `PORTUNUS_GRPC_ADDR=:50051` in the server environment. The server starts a gRPC listener on that address alongside the HTTP server.

Modules need it with TLS: set `PORTUNUS_TLS_CERT_FILE` and `PORTUNUS_TLS_KEY_FILE`. Current firmware always uses gRPC over TLS; there is no firmware option to enable it.

---

### gRPC HMAC verification fails

The gRPC path signs a canonical projection of the request fields (for example `access|{module_id}|{card_uid}|{nonce_hex}|{requested_at}|{door_closed}`; every field is included), not the protobuf bytes, and sends the signature as `x-portunus-sig` metadata. The HTTP path signs the raw body instead. The same `PORTUNUS_HMAC_SECRET` is used for both HTTP and gRPC: confirm the values match on both sides (see [`missing_signature` / HTTP 401](#missing_signature--http-401-on-device-requests) above).

## "the database is in use by a running server or another host command"

A host command (`admin reset-password`, `admin compact`, `archive restore`) found the database's lock (`portunus.db.lock`, beside the database) held. Stop the server (`sudo systemctl stop portunus-server`) and retry. The server refuses to start with `database lock:` for the same reason while a host command runs, or a second server uses the same database. The lock is released when its process exits, so a leftover lock file is harmless.

## Log archive: records older than 90 days are missing from the console

They have moved to the yearly archive files in `PORTUNUS_LOG_ARCHIVE_DIR`; the log pages say so above the table. Restore the days you need with `portunus-server archive restore` (see [Restore archived log records](setup_server.md#restore-archived-log-records-and-compact-the-database)), or set the thresholds to `0` to stop archiving. A nightly run that fails is a `log.archive` failure entry in the audit log, with why, and the rows stay in the main database; the Settings page shows how many wait to move.

