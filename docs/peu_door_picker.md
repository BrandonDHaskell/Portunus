# PEU door picker

A PEU (provisioning and enrollment unit) can carry a small touch screen. With it, a sponsor sees the doors they hold and ticks the ones a new card gets, instead of handing on all of them (audit Q12). Without a screen, the PEU works as before: the new card gets a copy of every door the sponsor holds.

The server side (the `ListSponsorDoors` call, the door pick on `ProvisionCredential`, the checks inside the enrollment write) is described in [api.md](api.md#post-v1sponsor_doors). This page covers the hardware, the firmware settings and what the sponsor sees.

## Hardware

Supported: a 320x240 **ILI9341** SPI screen with an **XPT2046** resistive touch controller, such as the boards marked "2.8 TFT SPI 240X320 v1.2". Those boards bring the touch controller out on separate `T_*` pins; a board without them has no touch panel (or a capacitive one, which is not supported).

Both chips share the MFRC522's SPI bus, each with its own chip select. The RFID reader, arm button, LED and reed switch keep their pins.

| Screen board pin | ESP32-S3 GPIO | Notes |
|---|---:|---|
| VCC | 3.3 V | The board's logic is 3.3 V |
| GND | GND | |
| CS | 9 | `PORTUNUS_LCD_CS_PIN` |
| RESET | 11 | `PORTUNUS_LCD_RST_PIN`; -1 if tied high |
| DC | 10 | `PORTUNUS_LCD_DC_PIN` |
| SDI (MOSI) | 15 | Shared with the MFRC522 |
| SCK | 17 | Shared |
| LED | 12 | `PORTUNUS_LCD_BL_PIN`, high for on |
| SDO (MISO) | not connected | See below |
| T_CLK | 17 | Shared SCK |
| T_CS | 13 | `PORTUNUS_TOUCH_CS_PIN` |
| T_DIN | 15 | Shared MOSI |
| T_DO | 16 | Shared MISO |
| T_IRQ | 14 | `PORTUNUS_TOUCH_IRQ_PIN`, low while pressed |
| SD_* | not connected | The PEU does not use the SD slot |

- **Leave the screen's SDO unconnected.** On these boards the display chip does not release MISO when it is not selected, which garbles reads from the touch controller and the RFID reader. The firmware never reads from the screen.
- **Backlight current.** Most v1.2 boards switch the backlight through a transistor, so a GPIO can drive the LED pin. If yours has none, drive it through an NPN transistor or a logic-level MOSFET: the bare backlight can draw more than a GPIO should supply.
- **A board that also runs the access control image needs pull-ups on CS and T_CS.** Only a PEU image with the display enabled drives GPIO 9 to 14. Under any other image the two chip selects float, and a touch controller that sees itself selected drives T_DO onto the shared MISO and garbles card reads. Fit 10k pull-ups from CS and T_CS to 3.3 V so both chips stay deselected whichever image is flashed.
- GPIO 9 to 14 are free of strapping, flash, USB and UART duties on the ESP32-S3, and GPIO 15 to 18 carry the shared SPI bus. GPIO 21 and 39 to 42 are also free if you need to move a pin, as are 1 and 2 outside the bench hardware tests (which use them for loopback jumpers). Avoid GPIO 33 to 37 on octal-PSRAM modules (see [Wiring reference](setup_firmware.md#wiring-reference)).

## Firmware settings

Under **Portunus Configuration → Module Variant → Provisioning Console Settings (PEU)**:

| Option | Default | Meaning |
|---|---|---|
| `PORTUNUS_ENABLE_DISPLAY` | `n` | A screen and touch panel are wired. Turn it on only when they are: the screen is write-only, so the firmware cannot detect a missing one, and a PEU that thinks it has a picker waits for taps nobody can make |
| `PORTUNUS_PICKER_TIMEOUT_MS` | `60000` | How long the picker waits for the sponsor. Every tap on a door or page button starts the wait again |
| `PORTUNUS_LCD_*_PIN`, `PORTUNUS_TOUCH_*_PIN` | as in the table | Pins |
| `PORTUNUS_LCD_SPI_MHZ` | `20` | Screen clock. Up to about 40 MHz; long jumper wires may need less |
| `PORTUNUS_LCD_FLIP` | `n` | Rotate the picture 180 degrees for how the screen is mounted |
| `PORTUNUS_LCD_BGR` | `y` | Panel colour order; turn off if red and blue are swapped |
| `PORTUNUS_LCD_INVERT` | `n` | Turn on if black shows as white |
| `PORTUNUS_TOUCH_X_MIN` ... `_Y_MAX` | 300 to 3800 | Touch calibration (below) |
| `PORTUNUS_TOUCH_SWAP_XY`, `_INVERT_X`, `_INVERT_Y` | `y`, `n`, `n` | Touch orientation |
| `PORTUNUS_TOUCH_LOG_RAW` | `n` | Log raw touch readings while calibrating |

The tracked board overlay `access_module/boards/bench-peu-picker.defaults` is the bench PEU with the screen on these pins. Build it with `task firmware:build:prod BOARD=bench-peu-picker`.

### Calibrating the touch panel

Resistive panels differ, and the defaults are typical values, not measured ones.

1. Turn on `PORTUNUS_TOUCH_LOG_RAW` and flash.
2. Arm the PEU and scan a sponsor card to open the picker. Press firmly near each edge, watching the serial monitor: each press logs its raw X and Y (after the swap) and the screen point it maps to.
3. If moving your finger left to right changes raw Y instead of raw X, flip `PORTUNUS_TOUCH_SWAP_XY`. If a value falls as you move right (or down), either flip `_INVERT_X` (`_INVERT_Y`) or enter the edge values reversed; both work.
4. Set `PORTUNUS_TOUCH_X_MIN` and `_X_MAX` to the raw X at the left and right edges, and `_Y_MIN` and `_Y_MAX` to the raw Y at the top and bottom.
5. Turn `PORTUNUS_TOUCH_LOG_RAW` off and save the board overlay (`task firmware:board:save NAME=<board>`).

## What the sponsor sees

1. **Idle.** "Press the button to enroll a card." The arm button wakes a sleeping PEU (the screen turns back on) and starts the flow.
2. **Sponsor.** "Scan your card." The PEU asks the server for the sponsor's doors and shows "Getting your doors".
3. **Picker.** The doors the sponsor holds, five to a page, each with a checkbox. **Up** and **Down** page through them; **Next** stays grey until at least one door is ticked; **Cancel** ends the flow. The page counter shows a `+` when the sponsor holds more than 32 doors: only the first 32 (by name) are listed and can be handed on.
4. **New card.** "Scan the new card."
5. **Confirm.** "Sponsor: scan your card again to send." Any other card cancels (audit Q16).
6. **Result.** Done, already known, not a sponsor, refused, not set up, doors changed, error or cancelled, then back to Idle.

The arm button cancels from any waiting step, including the picker. Each step times out: the card steps after `PORTUNUS_ARM_TIMEOUT_MS`, the picker after `PORTUNUS_PICKER_TIMEOUT_MS`, and waiting for the server after `PORTUNUS_PROVISION_TIMEOUT_MS`. The screen turns off when the PEU sleeps.

"Doors changed" means the sponsor's doors changed between the picker and the confirming scan (a grant was added, removed or renamed). The server refuses rather than guess which doors were meant; the sponsor starts again.

## How the pick is protected

- The door list is signed by the server over the request's nonce (`sponsor_doors_resp|...`). The PEU shows nothing that fails the check, so a forged list cannot make a sponsor tick a door they do not hold.
- The provision request carries the ticked rows (`door_mask`) and the list's digest (`doors_digest`), both in its signed projection.
- Inside the enrollment write, the server rebuilds the sponsor's list and copies only the ticked doors the sponsor still holds, with the sponsor's schedule and expiry cap. A different digest refuses with `DOORS_CHANGED`.

## Troubleshooting

| Symptom | Check |
|---|---|
| Screen stays dark | `PORTUNUS_ENABLE_DISPLAY`, the LED (backlight) pin and its transistor, VCC |
| Backlight on, picture blank or noisy | CS, DC and RESET pins; lower `PORTUNUS_LCD_SPI_MHZ` |
| Colours wrong | `PORTUNUS_LCD_BGR`, `PORTUNUS_LCD_INVERT` |
| Picture upside down | `PORTUNUS_LCD_FLIP`, then recalibrate the touch panel |
| Taps land in the wrong place | Calibrate (above) |
| Taps do nothing | T_IRQ and T_CS pins; with `PORTUNUS_TOUCH_LOG_RAW` on, a press must log a line |
| Card reads fail once the screen is wired | The screen's SDO must be unconnected |
| "Not set up" | The server does not know this PEU, or it is not commissioned as a PEU |
| "Error" right after the sponsor's scan | The server could not be reached, or its reply failed the signature check (see the serial log) |
