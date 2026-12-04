# Portunus: Module ID Plan

> **Status: implemented.** The derivation, the server's type check and the builder spec are described in [API: Modules](api.md#modules) and [Firmware setup: Building your own module](setup_firmware.md#building-your-own-module). This plan is kept for its reasoning.

## 1. Why

Every module reports an ID of the form `pm-dcb4d9142518` today, whether it is an access control unit (ACU) or a PEU. An account can't tell from the ID what a module does, and an ACU and a PEU look the same in the discovered list until someone checks their firmware.

Portunus is meant for builders: anyone with some firmware knowledge should be able to build an `access_module` for their own use (a door, a laser cutter interlock, a copy machine) on their own hardware. The hardware behind a module can vary freely, but its behavior is one of two FSMs: an **AC** module grants or denies, and a **PM** module provisions and enrolls (the PEU). The ID should say which.

## 2. Decisions

| # | Decision |
|---|---|
| M1 | A module ID is a **type prefix**, `ac-` or `pm-`, followed by **12 lowercase hex digits** of `SHA-256("{prefix}|{mac_hex}")`, where `mac_hex` is the module's factory MAC as 12 lowercase hex digits. Example: `ac-` plus the first 12 hex digits of `SHA-256("ac|dcb4d9142518")`. |
| M2 | The ID is **derived, never configured**: the firmware variant chosen at build time picks the prefix, and the chip supplies the MAC. Reflashing with the same variant keeps the ID; changing the variant changes it. |
| M3 | The server reads a module's **type from its prefix**: `ac-` is `access_control_unit`, `pm-` is `provisioning_enrollment_unit`. Commissioning no longer asks for a type, and refuses a type that disagrees with the prefix. |
| M4 | Modules already commissioned under the old `pm-{mac}` form keep their IDs and history. Moving one to the new firmware uses the existing **replace** flow: the new ID takes over the old module's door (or location), and the old ID is revoked. Grants belong to doors, so nobody's access changes. |
| M5 | **Pre-registration** (the server knowing a module's ID before it first connects) is future work. For now a module still appears as discovered and an account commissions it. |

The hash, rather than the bare MAC, ties the ID to the module's function as well as its chip (M2). Twelve hex digits (48 bits) make an accidental collision between two modules on one server negligible.

## 3. Builder spec

Any hardware that speaks the protocol can be a module. A builder's firmware must:

1. Choose its prefix from its function: `ac` or `pm`.
2. Take a 48-bit identifier unique to the hardware. The factory MAC is the default; other hardware may use any 48-bit value burned in at manufacture.
3. Report `{prefix}-{first 12 hex digits of SHA-256("{prefix}|{12 lowercase hex digits of the identifier}")}` as `module_id`.

Test vectors for the derivation go in `proto/testdata/module_id_vectors.txt`, checked by both the Go and the firmware test suites, as the HMAC vectors are. `setup_firmware.md` gets a "Building your own module" section with this spec and links to the protocol and HMAC vectors.

## 4. Changes

**Firmware:**
- `module_id.hpp` and `portunus_format_module_id` take the variant's prefix and compute the hash (mbedTLS SHA-256, already linked). The prefix comes from `CONFIG_PORTUNUS_MODULE_TYPE_*`, never from NVS.
- `task firmware:module-id` prints the ID for the variant in the current build profile.
- Host unit tests against the vectors.

**Server:**
- `moduleIDPattern` becomes `^(ac|pm)-[0-9a-f]{12}$`, and commissioning takes the type from the prefix (M3).
- Replace requires the new module to have the same type as the old one.
- Already-commissioned modules aren't re-validated, so legacy `pm-{mac}` modules keep working until they are replaced.
- The commission form and REST route drop the type input. A `module_type` sent to the REST route must match the prefix, or the request gets `400 module_type_mismatch`.

**Docs and project rules:**
- `CLAUDE.md` hazard #9 and the `module_id.hpp` comment describe the new derivation.
- `api.md`, `setup_server.md`, `setup_firmware.md` and `troubleshooting.md` update the ID form and the commissioning steps.

**One limitation of the transition:** a discovered module still on old firmware reports `pm-{mac}`, which the server reads as a PEU. An old-firmware ACU therefore can't be commissioned as an ACU any more; it needs the new firmware first. Already-commissioned modules are unaffected.

## 5. Phase

One PR covering firmware, server and docs, because the server and firmware must agree on the derivation and the vectors keep them honest.

**Tests:**
- the vectors on both sides;
- commissioning refuses a mismatched type;
- replace refuses a type change;
- a legacy commissioned `pm-{mac}` ACU keeps getting decisions;
- `task firmware:module-id` matches the firmware's own output.

## 6. Settled questions

1. **Existing modules:** the first deployment starts with a fresh database once this plan and the [credential lifecycle plan](member_lifecycle_plan.md) ship, so no deployed module needs moving. M4 still holds for any other database: no rows are renamed, and the replace flow moves a module to its new ID.
