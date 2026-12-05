/**
 *  main.cpp
 *  Portunus access module — application entry point.
 *
 * main.cpp is now a thin composition root.  It:
 *   1. Initialises platform services (NVS, WiFi, event bus).
 *   2. Constructs concrete module instances.
 *   3. Injects modules into the System FSM.
 *   4. Starts independent services (heartbeat, server comm).
 *   5. Starts the FSM (which owns card polling, event processing,
 *      unlock timing, door state monitoring, and feedback).
 *
 * All inter-component communication flows through the event bus.
 * The FSM is the top-level decision maker — main.cpp does not
 * subscribe to events or manage system state directly.
 */

#include "sdkconfig.h"

#include "portunus_types.hpp"
#include "error_codes.hpp"
#include "event_types.hpp"
#include "system_states.hpp"
#include "timing_config.hpp"
#include "event_bus.hpp"
#ifdef CONFIG_PORTUNUS_MODULE_TYPE_ACCESS_POINT
#include "system_fsm.hpp"
#endif
#ifdef CONFIG_PORTUNUS_MODULE_TYPE_PROVISIONING_CONSOLE
#include "provisioning_fsm.hpp"
#endif

/* Optional services (feature-gated) */
#ifdef CONFIG_PORTUNUS_ENABLE_HEARTBEAT
#include "heartbeat_service.hpp"
#endif

#ifdef CONFIG_PORTUNUS_ENABLE_WIFI
#include "wifi_mgr.hpp"
#include "network_config.hpp"
#include "server_comm.hpp"
#include "portunus_nvs.hpp"
#endif

/* Interface types — needed unconditionally for pointer declarations below */
#include "i_credential_reader.hpp"
#include "i_access_point.hpp"
#include "i_feedback.hpp"
#include "esp_timer_clock.hpp"

/* Concrete module implementations */
#ifdef CONFIG_PORTUNUS_ENABLE_MFRC522
#include "reader_mfrc522.hpp"
#endif
#ifdef CONFIG_PORTUNUS_ENABLE_DOOR_STRIKE
#include "access_point_gpio.hpp"
#endif
#ifdef CONFIG_PORTUNUS_ENABLE_LED
#include "feedback_led.hpp"
#endif
#if defined(CONFIG_PORTUNUS_MODULE_TYPE_PROVISIONING_CONSOLE) && defined(CONFIG_PORTUNUS_ENABLE_ARM_BUTTON)
#include "arm_button_gpio.hpp"
#endif
#if defined(CONFIG_PORTUNUS_MODULE_TYPE_PROVISIONING_CONSOLE) && defined(CONFIG_PORTUNUS_ENABLE_DISPLAY)
#include "display_ili9341.hpp"
#include "touch_xpt2046.hpp"
#endif

#include "nvs_flash.h"
#include "esp_log.h"
#include "esp_system.h"
#include "esp_random.h"
#include "esp_attr.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"

#include <inttypes.h>
#include <string.h>
#include <iterator>

/* COMP-01: every event bus subscriber this variant starts must fit, with a
 * slot to spare. A subscription the bus refuses makes that component's
 * start fail at boot (F12), so catch an over-budget configuration here, the
 * one place that knows which subscribers a variant wires. */
#ifdef CONFIG_PORTUNUS_MODULE_TYPE_ACCESS_POINT
static constexpr size_t kFsmSubscriptions = std::size(SystemFSM::kSubscribedEvents);
#else
static constexpr size_t kFsmSubscriptions = std::size(ProvisioningFSM::kSubscribedEvents);
#endif
#ifdef CONFIG_PORTUNUS_ENABLE_WIFI
static constexpr size_t kCommSubscriptions = SERVER_COMM_SUBSCRIPTION_COUNT;
#else
static constexpr size_t kCommSubscriptions = 0;
#endif
static_assert(kFsmSubscriptions + kCommSubscriptions < MAX_EVENT_SUBSCRIBERS,
              "event bus subscribers exceed CONFIG_PORTUNUS_MAX_EVENT_SUBSCRIBERS "
              "minus one spare slot: raise it in menuconfig");

static const char *TAG = "portunus";

/* ── Halting ───────────────────────────────────────────────────────────────── */

/* Boot failures in a row, kept across software resets in RTC memory (a power
 * cycle clears it; the magic tells a kept value from power-on garbage). */
static constexpr uint32_t kBootFailMagic = 0x504F4254u;   /* "POBT" */
RTC_NOINIT_ATTR static uint32_t s_boot_fail_magic;
RTC_NOINIT_ATTR static uint32_t s_boot_failures;

static uint32_t boot_failures(void)
{
    return s_boot_fail_magic == kBootFailMagic ? s_boot_failures : 0;
}

/* Restart after a boot failure instead of idling forever (FW-AV-01). Many
 * causes are transient (Wi-Fi, a brown-out during init), so retry, waiting
 * longer after each failure in a row, up to 5 minutes, so a lasting fault
 * does not spin. The strike was locked first thing in app_main and its pad
 * is held, so the door stays locked through the wait and the restart. */
[[noreturn]] static void halt_and_restart(const char *why)
{
    const uint32_t failures = boot_failures() + 1;
    s_boot_failures   = failures;
    s_boot_fail_magic = kBootFailMagic;

    const uint32_t shift    = failures > 6 ? 6 : failures - 1;   /* 5 s .. 320 s */
    uint32_t       delay_ms = 5000u << shift;
    if (delay_ms > 300000u) {
        delay_ms = 300000u;
    }
    ESP_LOGE(TAG, "System halted: %s (boot failure %" PRIu32 " in a row); restarting in %" PRIu32 " s",
             why, failures, delay_ms / 1000);
    vTaskDelay(pdMS_TO_TICKS(delay_ms));
    esp_restart();
}

/* ── Initialisation helpers ────────────────────────────────────────────────── */

/**
 * @brief Initialise NVS flash.
 *
 * Uses the standard ESP-IDF NVS API directly per the MVP design
 * (no custom HAL wrapper — see project plan §5.1).
 */
static portunus_err_t init_nvs(void)
{
    esp_err_t ret = nvs_flash_init();
    if (ret == ESP_ERR_NVS_NO_FREE_PAGES || ret == ESP_ERR_NVS_NEW_VERSION_FOUND) {
#ifdef CONFIG_PORTUNUS_ENV_DEV
        ESP_LOGW(TAG, "NVS partition truncated or version mismatch — erasing");
        ESP_ERROR_CHECK(nvs_flash_erase());
        ret = nvs_flash_init();
#else
        /* Erasing would wipe the provisioned secret and server address and
         * halt anyway: keep the data for an operator to recover (FW-AV-01). */
        ESP_LOGE(TAG, "NVS partition truncated or version mismatch (%s): not erasing in prod; "
                 "re-provision with 'task firmware:nvs:flash'", esp_err_to_name(ret));
        return PORTUNUS_FAIL;
#endif
    }
    if (ret != ESP_OK) {
        ESP_LOGE(TAG, "NVS init failed: %s", esp_err_to_name(ret));
        return PORTUNUS_FAIL;
    }
    ESP_LOGI(TAG, "NVS initialised");
    return PORTUNUS_OK;
}

/**
 * @brief Warn at boot when the image was built with insecure settings.
 *
 * `idf.py build` reuses whatever sdkconfig is in the tree, so a dev-profile
 * image can end up flashed on a door that should be running prod. This makes
 * that visible in the first lines of the serial log instead of surfacing only
 * as unexplained server rejections.
 */
static void log_build_security_profile(void)
{
    bool insecure = false;

#ifdef CONFIG_PORTUNUS_ENV_DEV
    insecure = true;
    ESP_LOGW(TAG, "  DEV BUILD: NVS-missing falls back to compile-time defaults");
#endif
#ifdef CONFIG_PORTUNUS_ENABLE_WIFI
  #ifndef CONFIG_PORTUNUS_USE_TLS
    insecure = true;
    ESP_LOGW(TAG, "  TLS OFF: server traffic is unencrypted");
  #endif
  #ifdef CONFIG_PORTUNUS_TLS_SKIP_VERIFY
    insecure = true;
    ESP_LOGW(TAG, "  TLS VERIFY OFF: server identity is not checked");
  #endif
  #ifndef CONFIG_PORTUNUS_HMAC_ENABLED
    insecure = true;
    ESP_LOGW(TAG, "  HMAC OFF: requests are unsigned (prod servers reject them)");
  #endif
#endif

    if (insecure) {
        ESP_LOGW(TAG, "  WARNING: insecure build, NOT for deployment.");
        ESP_LOGW(TAG, "  Rebuild with: task firmware:build:prod");
        ESP_LOGW(TAG, "========================================");
    }
}

/* ── Application entry point ──────────────────────────────────────────────── */

extern "C" void app_main(void)
{
    ESP_LOGI(TAG, "========================================");
    ESP_LOGI(TAG, "  Portunus Access Module v%s", PORTUNUS_FW_VERSION);
    ESP_LOGI(TAG, "========================================");
    log_build_security_profile();

    /* ── 0. Lock the door before anything else can fail or block ─────────── */
#if defined(CONFIG_PORTUNUS_MODULE_TYPE_ACCESS_POINT) && defined(CONFIG_PORTUNUS_ENABLE_DOOR_STRIKE)
    if (AccessPointGpio::lockEarly() != PORTUNUS_OK) {
        ESP_LOGE(TAG, "Strike could not be driven locked early; the FSM retries at init");
    }
#endif
    /* Card fingerprints in logs are keyed with random bytes that never
     * leave RAM, so a log line cannot be brute-forced back to its UID
     * (FW-SEC-03). Set before any task can read a card. */
    {
        uint8_t log_key[CREDENTIAL_LOG_KEY_LEN];
        esp_fill_random(log_key, sizeof(log_key));
        credential_log_id_set_key(log_key);
    }
    if (boot_failures() > 0) {
        ESP_LOGW(TAG, "Previous boot failed (%" PRIu32 " in a row)", boot_failures());
    }

    /* ── 1. NVS flash ────────────────────────────────────────────────────── */
    if (init_nvs() != PORTUNUS_OK) {
        halt_and_restart("NVS init failure");
    }

    /* ── 2. Load device configuration from NVS ──────────────────────────── */
#ifdef CONFIG_PORTUNUS_ENABLE_WIFI
    static portunus_device_config_t s_device_cfg{};
    {
        esp_err_t nvs_err = portunus_nvs_load(&s_device_cfg);
        if (nvs_err != ESP_OK) {
#ifdef CONFIG_PORTUNUS_ENV_DEV
            ESP_LOGW(TAG, "NVS config missing (%s) — using dev defaults",
                     esp_err_to_name(nvs_err));
            strlcpy(s_device_cfg.wifi_ssid,   CONFIG_PORTUNUS_DEV_WIFI_SSID,
                    sizeof(s_device_cfg.wifi_ssid));
            strlcpy(s_device_cfg.wifi_psk,    CONFIG_PORTUNUS_DEV_WIFI_PSK,
                    sizeof(s_device_cfg.wifi_psk));
            strlcpy(s_device_cfg.server_host, CONFIG_PORTUNUS_DEV_SERVER_HOST,
                    sizeof(s_device_cfg.server_host));
            s_device_cfg.grpc_port  = CONFIG_PORTUNUS_DEV_GRPC_PORT;
            s_device_cfg.hmac_secret[0] = '\0';  /* HMAC disabled in dev */
#else
            ESP_LOGE(TAG,
                     "NVS config missing (%s). "
                     "Run 'task firmware:nvs:gen && task firmware:nvs:flash' "
                     "to provision this device.",
                     esp_err_to_name(nvs_err));
            halt_and_restart("NVS config missing");
#endif
        }

        /* The module ID comes from the chip's factory MAC, never from NVS or
         * Kconfig: unique per chip, so replacement hardware is a new module
         * on the server and a revoked chip stays revoked. */
        if (portunus_module_id(s_device_cfg.module_id, sizeof(s_device_cfg.module_id)) != ESP_OK) {
            halt_and_restart("cannot read the chip's base MAC for the module ID");
        }
        ESP_LOGI(TAG, "Module ID: %s", s_device_cfg.module_id);
    }

    /* ── 3. WiFi connection ──────────────────────────────────────────────── */
    if (wifi_mgr_init(&s_device_cfg) != PORTUNUS_OK) {
        halt_and_restart("WiFi init failure");
    }

    portunus_err_t wifi_err = wifi_mgr_start();
    if (wifi_err == PORTUNUS_ERR_TIMEOUT) {
        ESP_LOGW(TAG, "WiFi not connected yet — continuing startup");
    } else if (wifi_err != PORTUNUS_OK) {
        halt_and_restart("WiFi start failure");
    }
#else
    ESP_LOGW(TAG, "WiFi disabled — skipping NVS config load and running offline");
#endif

    /* ── 4. Event bus ────────────────────────────────────────────────────── */
    if (event_bus_init() != PORTUNUS_OK) {
        halt_and_restart("event bus init failure");
    }

    /* ── 5. Construct module instances ───────────────────────────────────── */

    /*
     * Each module has static storage duration so it outlives
     * app_main's stack frame.  The FSM and its FreeRTOS tasks hold
     * pointers to these objects, so they must remain valid for the
     * lifetime of the program — static guarantees that.
     *
     * Modules whose hardware is disabled by Kconfig are not
     * constructed; a nullptr is passed to the FSM instead.
     */

#ifdef CONFIG_PORTUNUS_ENABLE_MFRC522
    static ReaderMfrc522 reader;
    ICredentialReader *reader_ptr = &reader;
#else
    ESP_LOGW(TAG, "MFRC522 disabled by configuration");
    ICredentialReader *reader_ptr = nullptr;
#endif

#ifdef CONFIG_PORTUNUS_ENABLE_DOOR_STRIKE
    static AccessPointGpio access_point;
    IAccessPoint *access_ptr = &access_point;
#else
    ESP_LOGW(TAG, "Door strike disabled by configuration");
    IAccessPoint *access_ptr = nullptr;
#endif

#ifdef CONFIG_PORTUNUS_ENABLE_LED
    static FeedbackLed feedback;
    IFeedback *feedback_ptr = &feedback;
#else
    ESP_LOGW(TAG, "LED disabled by configuration");
    IFeedback *feedback_ptr = nullptr;
#endif

    /* ── 6. Construct and initialise FSM ─────────────────────────────────── */

#ifdef CONFIG_PORTUNUS_MODULE_TYPE_ACCESS_POINT
    static SystemFSM fsm(reader_ptr, access_ptr, feedback_ptr, &default_clock());
    ESP_LOGI(TAG, "Variant: ACCESS_POINT");
#else
    /* Provisioning console: no door-strike hardware needed. */
    (void)access_ptr;

#if defined(CONFIG_PORTUNUS_ENABLE_ARM_BUTTON)
    static ArmButtonGpio arm_button(
        static_cast<gpio_num_t>(CONFIG_PORTUNUS_ARM_BUTTON_PIN),
        CONFIG_PORTUNUS_ARM_BUTTON_ACTIVE_LOW
    );
    IArm *arm_ptr = &arm_button;
#else
    IArm *arm_ptr = nullptr;
#endif

#if defined(CONFIG_PORTUNUS_ENABLE_DISPLAY)
    /* Screen and touch for the door picker (audit Q12), on the reader's SPI
     * bus; the FSM initialises them after the reader. */
    static DisplayIli9341 display;
    static TouchXpt2046   touch(DisplayIli9341::kWidth, DisplayIli9341::kHeight);
    IDisplay *display_ptr = &display;
    ITouch   *touch_ptr   = &touch;
#else
    IDisplay *display_ptr = nullptr;
    ITouch   *touch_ptr   = nullptr;
#endif

    static ProvisioningFSM fsm(reader_ptr, feedback_ptr, arm_ptr, &default_clock(),
                               display_ptr, touch_ptr);
    ESP_LOGI(TAG, "Variant: PROVISIONING_CONSOLE");
#endif

    if (fsm.init() != PORTUNUS_OK) {
        halt_and_restart("FSM init failure");
    }

    /* ── 7. Start independent services ───────────────────────────────────── */

    /* server_comm subscribes before the heartbeat service starts, because the
     * first heartbeat is published immediately and would otherwise be lost. */
#ifdef CONFIG_PORTUNUS_ENABLE_WIFI
    if (server_comm_init(&s_device_cfg) != PORTUNUS_OK) {
        ESP_LOGE(TAG, "Server comm init failed — running in offline mode");
    }
#endif

#ifdef CONFIG_PORTUNUS_ENABLE_HEARTBEAT
    if (heartbeat_service_start() != PORTUNUS_OK) {
        ESP_LOGE(TAG, "Heartbeat service start failed — continuing without heartbeat");
    }
#else
    ESP_LOGW(TAG, "Heartbeat service disabled by configuration");
#endif

    /* ── 8. Start FSM ────────────────────────────────────────────────────── */
    if (fsm.start() != PORTUNUS_OK) {
        halt_and_restart("FSM start failure");
    }

    s_boot_failures = 0;   /* a clean boot resets the backoff */
    ESP_LOGI(TAG, "System operational — FSM running");
    ESP_LOGI(TAG, "Free heap: %" PRIu32 " bytes", esp_get_free_heap_size());

    /* app_main returns; FreeRTOS scheduler continues running tasks. */
}