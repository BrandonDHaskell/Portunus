# Portunus: Hardware Drivers

Each driver in this directory implements a Portunus interface from
`components/portunus_interfaces/`.  The directory and file naming convention
uses the **interface name as a prefix** so that drivers sort by interface:

| Directory              | Implements           | Hardware                          |
|------------------------|----------------------|-----------------------------------|
| `access_point_gpio/`   | `IAccessPoint`       | GPIO door strike + reed switch    |
| `arm_button_gpio/`     | `IArm`               | GPIO arm button (provisioning console) |
| `display_ili9341/`     | `IDisplay`           | ILI9341 320x240 SPI screen (PEU door picker) |
| `feedback_led/`        | `IFeedback`          | Single GPIO status LED            |
| `reader_mfrc522/`      | `ICredentialReader`  | NXP MFRC522 SPI RFID reader      |
| `touch_xpt2046/`       | `ITouch`             | XPT2046 resistive touch panel (PEU door picker) |

`spi_bus/` implements no interface: it sets up the SPI bus the MFRC522, the
screen and the touch panel share, once, for whichever initialises first.

## Adding a new driver

1. **Pick the interface** your hardware fulfils (e.g. `ICredentialReader`).
2. **Create a directory** under `drivers/` prefixed with the interface name:
   `reader_pn532/`, `feedback_buzzer/`, `access_point_ble/`, etc.
3. **Copy the structure** from an existing driver of the same interface type.
4. **Implement the interface** in a class whose name matches the directory
   (e.g. `class ReaderPn532 : public ICredentialReader`).
5. All **`.hpp` files go in `include/`**, all **`.cpp` files go in `src/`**.
   The public interface header and internal HAL headers coexist in
   `include/` — external code uses only the interface class.
6. **Register the component** in `CMakeLists.txt` with `REQUIRES` pointing
   at `portunus_interfaces`, `portunus_config`, `portunus_types`, and any
   ESP-IDF peripheral drivers you need.
7. **Wire it up** in `main/main.cpp`: construct your driver behind its
   Kconfig toggle and pass it to the FSM constructor (`SystemFSM`, or
   `ProvisioningFSM` for the provisioning console), or `nullptr` when the
   hardware is disabled. No other files need to change.

## Component layout

```
reader_pn532/                   ← example new driver
├── CMakeLists.txt              ← REQUIRES portunus_interfaces, driver, ...
├── include/
│   ├── reader_pn532.hpp        ← public: class ReaderPn532 : public ICredentialReader
│   └── pn532_hal.hpp           ← internal: I²C HAL declarations
└── src/
    ├── reader_pn532.cpp         ← interface method implementations
    └── pn532_hal.cpp            ← internal: I²C register-level driver
```

The build system finds new directories under `drivers/` through
`EXTRA_COMPONENT_DIRS`, so the root `CMakeLists.txt` needs no edit. Add the
component to `PRIV_REQUIRES` in `main/CMakeLists.txt`, which lists every driver
`main.cpp` may construct; the Kconfig toggle decides at compile time whether
`main.cpp` constructs it.
