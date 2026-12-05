/**
 * @file provisioning_fsm.cpp
 * @brief PEU (Provisioning & Enrollment Unit) capture-only FSM.
 *
 * Capture path:
 *   Armed → card tap → CAPTURE_SEND → server parks as pending_authorization.
 *   No operator badge involved; admin approves later via the web UI.
 *
 * The arm button cycles: IDLE → ARMED → IDLE (press again to cancel).
 * Timeouts auto-cancel any armed state and return to Idle (or Armed if
 * no arm button is present).
 */

#include "provisioning_fsm.hpp"
#include "event_bus.hpp"
#include "error_codes.hpp"
#include "credential_types.h"
#include "sdkconfig.h"

#ifdef CONFIG_PORTUNUS_ENABLE_WIFI
#include "wifi_mgr.hpp"
#endif

#include "esp_log.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "freertos/queue.h"
#include "freertos/semphr.h"

#include <string.h>
#include <inttypes.h>

static const char *TAG = "peu_fsm";

/* stop() waits this long for each task (see SystemFSM). */
#define FSM_STOP_TIMEOUT_MS  2000

/* ── Task configuration ───────────────────────────────────────────────────── */

static const int FSM_TASK_STACK      = 4096;
static const int FSM_TASK_PRIORITY   = 5;
static const int POLL_TASK_STACK     = 4096;
static const int POLL_TASK_PRIORITY  = 4;
static const int FSM_EVENT_QUEUE_LEN = 8;
static const int FSM_POLL_INTERVAL_MS = 100;

static const int CARD_REREAD_DELAY_MS     = 1000;

/* While the picker shows, the poll task samples the touch panel this often
 * so a short tap is not missed; the arm button keeps its 100 ms rate, which
 * its debounce counts samples at. */
static const int TOUCH_POLL_INTERVAL_MS = 30;

/* ── Constructor ──────────────────────────────────────────────────────────── */

ProvisioningFSM::ProvisioningFSM(ICredentialReader *reader,
                                 IFeedback         *feedback,
                                 IArm              *arm,
                                 IClock            *clock,
                                 IDisplay          *display,
                                 ITouch            *touch)
    : m_reader(reader)
    , m_feedback(feedback)
    , m_arm(arm)
    , m_clock(clock)
    , m_display(display)
    , m_touch(touch)
    , m_screen(nullptr)
{}

/* ── init() ───────────────────────────────────────────────────────────────── */

portunus_err_t ProvisioningFSM::init()
{
    ESP_LOGI(TAG, "Initialising PEU FSM");

    if (m_reader != nullptr) {
        portunus_err_t err = m_reader->init();
        if (err == PORTUNUS_OK) {
            m_has_reader = true;
            ESP_LOGI(TAG, "Credential reader: OK");
        } else {
            ESP_LOGE(TAG, "Credential reader init failed (0x%" PRIx32 ")", (uint32_t)err);
            return err; // reader is mandatory for PEU
        }
    } else {
        ESP_LOGE(TAG, "Credential reader not present — PEU requires a reader");
        return PORTUNUS_FAIL;
    }

    if (m_feedback != nullptr) {
        portunus_err_t err = m_feedback->init();
        if (err == PORTUNUS_OK) {
            m_has_feedback = true;
            ESP_LOGI(TAG, "Feedback: OK");
        } else {
            m_has_feedback = false;
            ESP_LOGW(TAG, "Feedback init failed (0x%" PRIx32 ") — LED disabled", (uint32_t)err);
        }
    } else {
        m_has_feedback = false;
        ESP_LOGW(TAG, "Feedback: not present");
    }

    if (m_arm != nullptr) {
        portunus_err_t err = m_arm->init();
        if (err == PORTUNUS_OK) {
            m_has_arm = true;
            ESP_LOGI(TAG, "Arm button: OK");
        } else {
            m_has_arm = false;
            ESP_LOGW(TAG, "Arm button init failed (0x%" PRIx32 ") — always-armed mode",
                     (uint32_t)err);
        }
    } else {
        m_has_arm = false;
        ESP_LOGW(TAG, "Arm button: not present — always-armed mode");
    }

    /* The screen and touch panel share the reader's SPI bus, which the
     * reader's init() set up above. A screen without working touch still
     * shows each step; the picker needs both. */
    if (m_display != nullptr) {
        portunus_err_t err = m_display->init();
        m_has_display = (err == PORTUNUS_OK);
        if (m_has_display) {
            m_screen = PeuScreen(m_display);
            ESP_LOGI(TAG, "Display: OK");
        } else {
            ESP_LOGW(TAG, "Display init failed (0x%" PRIx32 "), LED only", (uint32_t)err);
        }
    }
    if (m_has_display && m_touch != nullptr) {
        portunus_err_t err = m_touch->init();
        m_has_picker = (err == PORTUNUS_OK);
        if (!m_has_picker) {
            ESP_LOGW(TAG, "Touch init failed (0x%" PRIx32 "), no door picker: "
                     "sponsors hand on every door they hold", (uint32_t)err);
        }
    }

#ifdef CONFIG_PORTUNUS_ENABLE_WIFI
    m_has_network = wifi_mgr_is_connected();
#endif

    m_event_queue = xQueueCreate(FSM_EVENT_QUEUE_LEN, sizeof(portunus_event_t));
    if (m_event_queue == nullptr) {
        ESP_LOGE(TAG, "Failed to create FSM event queue");
        return PORTUNUS_ERR_QUEUE_CREATE;
    }

    ESP_LOGI(TAG, "Capabilities: reader=%d feedback=%d arm=%d network=%d display=%d picker=%d",
             m_has_reader, m_has_feedback, m_has_arm, m_has_network, m_has_display,
             m_has_picker);

    return PORTUNUS_OK;
}

/* ── start() ──────────────────────────────────────────────────────────────── */

portunus_err_t ProvisioningFSM::start()
{
    ESP_LOGI(TAG, "Starting PEU FSM");

    if (m_fsm_task_handle != nullptr || m_poll_task_handle != nullptr) {
        return PORTUNUS_ERR_ALREADY_INIT;
    }
    if (m_event_queue == nullptr) {
        return PORTUNUS_ERR_NOT_INIT;
    }
    if (m_fsm_exited == nullptr) {
        m_fsm_exited = xSemaphoreCreateBinary();
    }
    if (m_poll_exited == nullptr) {
        m_poll_exited = xSemaphoreCreateBinary();
    }
    if (m_fsm_exited == nullptr || m_poll_exited == nullptr) {
        return PORTUNUS_ERR_TASK_CREATE;
    }
    m_stop_requested = false;

    /* A missing subscription would leave the FSM deaf to card reads or
     * results, so treat any failure as fatal. */
    for (portunus_event_id_t id : kSubscribedEvents) {
        portunus_err_t err = event_bus_subscribe(id, on_event_bus_event, this);
        if (err != PORTUNUS_OK) {
            ESP_LOGE(TAG, "Subscribe to event 0x%04x failed (0x%" PRIx32 ")",
                     (unsigned)id, (uint32_t)err);
            for (portunus_event_id_t done : kSubscribedEvents) {
                if (done == id) {
                    break;
                }
                (void)event_bus_unsubscribe(done, on_event_bus_event, this);
            }
            return PORTUNUS_ERR_SUBSCRIBE;
        }
    }
    m_subscribed = true;

    BaseType_t ret = xTaskCreate(
        fsm_task_entry, "peu_fsm",
        FSM_TASK_STACK, this, FSM_TASK_PRIORITY, &m_fsm_task_handle);
    if (ret != pdPASS) {
        ESP_LOGE(TAG, "Failed to create FSM task");
        m_fsm_task_handle = nullptr;
        (void)stop();
        return PORTUNUS_ERR_TASK_CREATE;
    }

    ret = xTaskCreate(
        poll_task_entry, "peu_poll",
        POLL_TASK_STACK, this, POLL_TASK_PRIORITY, &m_poll_task_handle);
    if (ret != pdPASS) {
        ESP_LOGE(TAG, "Failed to create poll task");
        m_poll_task_handle = nullptr;
        (void)stop();
        return PORTUNUS_ERR_TASK_CREATE;
    }

    enter_initial_state();

    ESP_LOGI(TAG, "PEU FSM running: provision_timeout=%dms  arm_timeout=%dms",
             CONFIG_PORTUNUS_PROVISION_TIMEOUT_MS,
             CONFIG_PORTUNUS_ARM_TIMEOUT_MS);

    return PORTUNUS_OK;
}

/* ── stop() ───────────────────────────────────────────────────────────────── */

portunus_err_t ProvisioningFSM::stop()
{
    if (m_fsm_task_handle == nullptr && m_poll_task_handle == nullptr && !m_subscribed) {
        return PORTUNUS_OK;
    }

    if (m_subscribed) {
        for (portunus_event_id_t id : kSubscribedEvents) {
            (void)event_bus_unsubscribe(id, on_event_bus_event, this);
        }
        m_subscribed = false;
    }

    m_stop_requested = true;
    if (m_poll_task_handle != nullptr) {
        xTaskNotifyGive(m_poll_task_handle);
        if (xSemaphoreTake(m_poll_exited, pdMS_TO_TICKS(FSM_STOP_TIMEOUT_MS)) != pdTRUE) {
            ESP_LOGE(TAG, "Poll task did not stop within %d ms", FSM_STOP_TIMEOUT_MS);
            return PORTUNUS_ERR_TIMEOUT;
        }
        m_poll_task_handle = nullptr;
    }
    if (m_fsm_task_handle != nullptr) {
        const portunus_event_t wake = {};          /* EVENT_NONE: cut the queue wait short */
        (void)xQueueSendToFront(m_event_queue, &wake, 0);
        if (xSemaphoreTake(m_fsm_exited, pdMS_TO_TICKS(FSM_STOP_TIMEOUT_MS)) != pdTRUE) {
            ESP_LOGE(TAG, "FSM task did not stop within %d ms", FSM_STOP_TIMEOUT_MS);
            return PORTUNUS_ERR_TIMEOUT;
        }
        m_fsm_task_handle = nullptr;
    }

    (void)xQueueReset(m_event_queue);
    m_state       = PEU_STATE_IDLE;
    m_deadline_ms = 0;
    if (m_has_feedback) {
        m_feedback->indicate(feedback_type_t::NONE);
    }
    m_screen.off();
    ESP_LOGI(TAG, "PEU FSM stopped");
    return PORTUNUS_OK;
}

ProvisioningFSM::~ProvisioningFSM()
{
    if (stop() == PORTUNUS_ERR_TIMEOUT) {
        ESP_LOGE(TAG, "ProvisioningFSM destroyed while a task is still running");
        return;
    }
    if (m_event_queue != nullptr) {
        vQueueDelete(m_event_queue);
    }
    if (m_fsm_exited != nullptr) {
        vSemaphoreDelete(m_fsm_exited);
    }
    if (m_poll_exited != nullptr) {
        vSemaphoreDelete(m_poll_exited);
    }
}

/* ── Event bus bridge ─────────────────────────────────────────────────────── */

void ProvisioningFSM::on_event_bus_event(const portunus_event_t *event, void *ctx)
{
    auto *fsm = static_cast<ProvisioningFSM *>(ctx);
    if (fsm->m_event_queue == nullptr) { return; }
    if (xQueueSend(fsm->m_event_queue, event, pdMS_TO_TICKS(10)) != pdTRUE) {
        ESP_LOGW(TAG, "FSM queue full: dropped event 0x%04x", event->id);
        fsm->m_dropped++;
        event_bus_note_subscriber_drop();
    }
}

/* ── Task entry points ────────────────────────────────────────────────────── */

void ProvisioningFSM::fsm_task_entry(void *arg)
{
    static_cast<ProvisioningFSM *>(arg)->run();
}

void ProvisioningFSM::poll_task_entry(void *arg)
{
    static_cast<ProvisioningFSM *>(arg)->poll();
}

/* ── Poll task: arm button + credential reader ────────────────────────────── */

void ProvisioningFSM::poll()
{
    const TickType_t poll_interval = pdMS_TO_TICKS(FSM_POLL_INTERVAL_MS);
    const TickType_t reread_delay  = pdMS_TO_TICKS(CARD_REREAD_DELAY_MS);

    /* Delays are notification waits so stop() can cut them short. */
    while (!m_stop_requested) {
        // Always poll the arm button — it needs to fire from SLEEP to wake up.
        const int64_t now = m_clock->now_ms();
        const bool arm_due = m_state != PEU_STATE_SELECT_DOORS ||
                             now - m_last_arm_poll_ms >= FSM_POLL_INTERVAL_MS - TOUCH_POLL_INTERVAL_MS / 2;
        if (arm_due) {
            m_last_arm_poll_ms = now;
        }
        if (arm_due && m_has_arm && m_arm->poll_arm()) {
            portunus_event_t evt;
            memset(&evt, 0, sizeof(evt));
            evt.id = EVENT_ARM_REQUESTED;
            if (event_bus_publish(&evt) != PORTUNUS_OK) {
                m_dropped++;   /* lost arm press: logged, the user presses again */
            }
        }

        // Poll the credential reader only while a step is waiting for a card.
        const peu_state_t st = m_state;
        if (st == PEU_STATE_ARMED || st == PEU_STATE_AWAIT_NEW_CARD || st == PEU_STATE_AWAIT_CONFIRM) {
            credential_t cred;
            if (m_reader->read(&cred) == PORTUNUS_OK) {
                portunus_event_t evt;
                memset(&evt, 0, sizeof(evt));
                evt.id                               = EVENT_CREDENTIAL_READ;
                evt.payload.credential_read.credential   = cred;
                evt.payload.credential_read.timestamp_ms = m_clock->now_ms();
                if (event_bus_publish(&evt) != PORTUNUS_OK) {
                    m_dropped++;   /* lost card tap: logged, the user taps again */
                }

                m_reader->halt();
                (void)ulTaskNotifyTake(pdTRUE, reread_delay);
                continue;
            }
        }

        if (st == PEU_STATE_SELECT_DOORS) {
            poll_touch();
            (void)ulTaskNotifyTake(pdTRUE, pdMS_TO_TICKS(TOUCH_POLL_INTERVAL_MS));
            continue;
        }
        (void)m_tap.feed(false);   /* a press held into the picker is not a tap */
        (void)ulTaskNotifyTake(pdTRUE, poll_interval);
    }

    xSemaphoreGive(m_poll_exited);
    vTaskDelete(nullptr);
}

void ProvisioningFSM::poll_touch()
{
    if (!m_has_picker) {
        return;
    }
    touch_point_t pt{};
    const bool pressed = m_touch->read(&pt);
    if (!m_tap.feed(pressed)) {
        return;
    }
    portunus_event_t evt;
    memset(&evt, 0, sizeof(evt));
    evt.id                   = EVENT_TOUCH_TAP;
    evt.payload.touch_tap.x  = pt.x;
    evt.payload.touch_tap.y  = pt.y;
    if (event_bus_publish(&evt) != PORTUNUS_OK) {
        m_dropped++;   /* lost tap: logged, the sponsor taps again */
    }
}

/* ── FSM main loop ────────────────────────────────────────────────────────── */

void ProvisioningFSM::run()
{
    const TickType_t timeout = pdMS_TO_TICKS(FSM_POLL_INTERVAL_MS);

    while (!m_stop_requested) {
        (void)receive_and_process(timeout);
        check_dropped_events();
        check_timeout();

#ifdef CONFIG_PORTUNUS_ENABLE_WIFI
        m_has_network = wifi_mgr_is_connected();
#endif
    }

    xSemaphoreGive(m_fsm_exited);
    vTaskDelete(nullptr);
}

/* ── Event processing ─────────────────────────────────────────────────────── */

bool ProvisioningFSM::receive_and_process(TickType_t timeout)
{
    portunus_event_t event;
    if (xQueueReceive(m_event_queue, &event, timeout) != pdTRUE) {
        return false;
    }
    switch (queue_pressure_sample(m_queue_pressure, uxQueueMessagesWaiting(m_event_queue),
                                  FSM_EVENT_QUEUE_LEN)) {
    case queue_pressure_event_t::HIGH:
        ESP_LOGW(TAG, "FSM event queue consistently near full (%d deep)", FSM_EVENT_QUEUE_LEN);
        break;
    case queue_pressure_event_t::RECOVERED:
        ESP_LOGI(TAG, "FSM event queue pressure cleared");
        break;
    default:
        break;
    }
    process_event(event);
    return true;
}

/* While a capture is in flight the lost event was most likely its result:
 * show the error now rather than after the capture timeout. In any other
 * state it was a card tap or an arm press; an error pattern on a sleeping or
 * idle console would only confuse, and the user simply retries (D-T5). */
void ProvisioningFSM::check_dropped_events()
{
    const uint32_t dropped = m_dropped.load();
    if (dropped == m_dropped_seen) {
        return;
    }
    ESP_LOGE(TAG, "%" PRIu32 " event(s) lost to a full queue (%" PRIu32 " since boot)",
             dropped - m_dropped_seen, dropped);
    m_dropped_seen = dropped;
    if (m_state == PEU_STATE_CAPTURE_SEND || m_state == PEU_STATE_LOAD_DOORS) {
        enter_result(feedback_type_t::PEU_RESULT_ERROR, peu_screen_t::SERVER_ERROR);
    }
}

void ProvisioningFSM::process_event(const portunus_event_t &event)
{
    switch (event.id) {
    case EVENT_ARM_REQUESTED:
        handle_arm_requested();
        break;
    case EVENT_CREDENTIAL_READ:
        handle_credential_read(&event.payload.credential_read);
        break;
    case EVENT_PROVISION_SUCCESS:
    case EVENT_PROVISION_FAILED:
        handle_provision_result(&event.payload.provision_result);
        break;
    case EVENT_SPONSOR_DOORS_RESULT:
        handle_sponsor_doors_result(&event.payload.sponsor_doors_result);
        break;
    case EVENT_TOUCH_TAP:
        handle_touch_tap(&event.payload.touch_tap);
        break;
    default:
        break;
    }
}

void ProvisioningFSM::check_timeout()
{
    if (m_deadline_ms == 0 || m_clock->now_ms() < m_deadline_ms) {
        return;
    }
    m_deadline_ms = 0;

    switch (m_state) {
    case PEU_STATE_IDLE:
        ESP_LOGI(TAG, "Idle timeout — entering Sleep");
        enter_sleep();
        break;

    case PEU_STATE_ARMED:
    case PEU_STATE_AWAIT_NEW_CARD:
    case PEU_STATE_AWAIT_CONFIRM:
        ESP_LOGW(TAG, "Timeout waiting for a card (state %d) — cancelling", (int)m_state.load());
        cancel_flow();
        break;

    case PEU_STATE_SELECT_DOORS:
        ESP_LOGW(TAG, "No door picked within %d ms, cancelling", CONFIG_PORTUNUS_PICKER_TIMEOUT_MS);
        cancel_flow();
        break;

    case PEU_STATE_LOAD_DOORS:
        ESP_LOGW(TAG, "No door list after %d ms, showing error",
                 CONFIG_PORTUNUS_PROVISION_TIMEOUT_MS);
        enter_result(feedback_type_t::PEU_RESULT_ERROR, peu_screen_t::SERVER_ERROR);
        break;

    case PEU_STATE_CAPTURE_SEND:
        ESP_LOGW(TAG, "No provisioning result after %d ms, showing error",
                 CONFIG_PORTUNUS_PROVISION_TIMEOUT_MS);
        enter_result(feedback_type_t::PEU_RESULT_ERROR, peu_screen_t::SERVER_ERROR);
        break;

    case PEU_STATE_RESULT:
        enter_idle_after_result();
        break;

    default:
        break;
    }
}

/* ── Event handlers ───────────────────────────────────────────────────────── */

void ProvisioningFSM::handle_arm_requested()
{
    switch (m_state) {
    case PEU_STATE_SLEEP:
        ESP_LOGI(TAG, "Arm button (from SLEEP) → IDLE");
        enter_idle();
        break;

    case PEU_STATE_IDLE:
        ESP_LOGI(TAG, "Arm button (from IDLE) → ARMED");
        enter_armed();
        break;

    case PEU_STATE_ARMED:
    case PEU_STATE_LOAD_DOORS:
    case PEU_STATE_SELECT_DOORS:
    case PEU_STATE_AWAIT_NEW_CARD:
    case PEU_STATE_AWAIT_CONFIRM:
        ESP_LOGI(TAG, "Arm button (state %d) → IDLE (cancel)", (int)m_state.load());
        cancel_flow();
        break;

    default:
        // Arm button ignored during SEND and RESULT states.
        break;
    }
}

void ProvisioningFSM::handle_credential_read(const event_credential_read_t *cred)
{
    char log_id[CREDENTIAL_LOG_ID_LEN];
    credential_uid_to_log_id(&cred->credential, log_id, sizeof(log_id));

    switch (m_state) {
    case PEU_STATE_ARMED:
        ESP_LOGI(TAG, "Sponsor card: id=%s", log_id);
        m_sponsor = cred->credential;
        if (m_has_picker) {
            enter_load_doors();
        } else {
            enter_await_new_card();
        }
        return;

    case PEU_STATE_AWAIT_NEW_CARD:
        if (same_card(cred->credential, m_sponsor)) {
            /* The sponsor tapped again too soon: keep waiting for the new card. */
            ESP_LOGI(TAG, "Sponsor card again at the new-card step, still waiting for the new card");
            return;
        }
        ESP_LOGI(TAG, "New card: id=%s", log_id);
        m_new_card = cred->credential;
        enter_await_confirm();
        return;

    case PEU_STATE_AWAIT_CONFIRM:
        if (!same_card(cred->credential, m_sponsor)) {
            ESP_LOGW(TAG, "Another card (id=%s) at confirm — cancelled", log_id);
            forget_cards();
            enter_result(feedback_type_t::PEU_RESULT_CANCELLED, peu_screen_t::CANCELLED);
            return;
        }
        ESP_LOGI(TAG, "Sponsor confirmed — sending");
        break;

    default:
        ESP_LOGD(TAG, "Credential read ignored in state %d", (int)m_state.load());
        return;
    }

    if (!publish_sponsor_request()) {
        /* The request never left: say so now instead of waiting it out. */
        ESP_LOGE(TAG, "Sponsor request not published (event bus full)");
        enter_result(feedback_type_t::PEU_RESULT_ERROR, peu_screen_t::SERVER_ERROR);
        return;
    }
    m_state = PEU_STATE_CAPTURE_SEND;
    /* server_comm may drop the request (WiFi down, queue full) or the reply
     * may never come; without a deadline the PEU would wait until reboot. */
    m_deadline_ms = m_clock->now_ms() + CONFIG_PORTUNUS_PROVISION_TIMEOUT_MS;
    if (m_has_feedback) {
        m_feedback->indicate(feedback_type_t::CARD_READ);
    }
    m_screen.show(peu_screen_t::SENDING);
}

void ProvisioningFSM::handle_sponsor_doors_result(const event_sponsor_doors_result_t *result)
{
    if (m_state != PEU_STATE_LOAD_DOORS || result->seq != m_doors_seq) {
        return;   /* an answer to an abandoned request */
    }

    switch (result->reason) {
    case SPONSOR_DOORS_RESULT_OK:
        break;
    case SPONSOR_DOORS_RESULT_UNAUTHORIZED:
        ESP_LOGW(TAG, "Door list refused: this PEU is not commissioned as one");
        forget_cards();
        enter_result(feedback_type_t::PEU_RESULT_UNAUTHORIZED, peu_screen_t::NOT_SET_UP);
        return;
    case SPONSOR_DOORS_RESULT_SPONSOR_NOT_ACTIVE:
        ESP_LOGW(TAG, "Door list refused: the sponsor card cannot sponsor");
        forget_cards();
        enter_result(feedback_type_t::PEU_RESULT_UNAUTHORIZED, peu_screen_t::NOT_SPONSOR);
        return;
    default:
        ESP_LOGE(TAG, "Door list failed (%d)", (int)result->reason);
        forget_cards();
        enter_result(feedback_type_t::PEU_RESULT_ERROR, peu_screen_t::SERVER_ERROR);
        return;
    }

    if (!door_list_get(result->seq, &m_doors) || m_doors.count > DOOR_LIST_MAX) {
        ESP_LOGE(TAG, "Door list %" PRIu32 " missing from its slot", result->seq);
        forget_cards();
        enter_result(feedback_type_t::PEU_RESULT_ERROR, peu_screen_t::SERVER_ERROR);
        return;
    }
    if (m_doors.count == 0) {
        ESP_LOGW(TAG, "The sponsor holds no doors to hand on");
        forget_cards();
        enter_result(feedback_type_t::PEU_RESULT_UNAUTHORIZED, peu_screen_t::NO_DOORS);
        return;
    }
    ESP_LOGI(TAG, "Door list: %u door(s)%s", (unsigned)m_doors.count,
             m_doors.truncated ? " (more not shown)" : "");
    enter_select_doors();
}

void ProvisioningFSM::handle_touch_tap(const event_touch_tap_t *tap)
{
    if (m_state != PEU_STATE_SELECT_DOORS) {
        return;
    }
    switch (m_picker.tap(tap->x, tap->y)) {
    case picker_action_t::TOGGLED:
    case picker_action_t::PAGED:
        /* The sponsor is still choosing: give them the full time again. */
        m_deadline_ms = m_clock->now_ms() + CONFIG_PORTUNUS_PICKER_TIMEOUT_MS;
        m_screen.show_picker(m_picker, m_doors);
        break;
    case picker_action_t::CANCEL:
        ESP_LOGI(TAG, "Picker cancelled");
        forget_cards();
        enter_result(feedback_type_t::PEU_RESULT_CANCELLED, peu_screen_t::CANCELLED);
        break;
    case picker_action_t::NEXT:
        ESP_LOGI(TAG, "Doors picked: mask=0x%08" PRIx32, m_picker.mask());
        m_has_pick = true;
        enter_await_new_card();
        break;
    case picker_action_t::NONE:
        break;
    }
}

void ProvisioningFSM::handle_provision_result(const event_provision_result_t *result)
{
    if (m_state != PEU_STATE_CAPTURE_SEND) {
        return;
    }

    feedback_type_t fb;
    peu_screen_t    screen;
    switch (result->reason) {
    case PROVISION_RESULT_ENROLLED:
        ESP_LOGI(TAG, "Enrolled: credential %s", result->credential_id);
        fb     = feedback_type_t::PEU_RESULT_SUCCESS;
        screen = peu_screen_t::DONE;
        break;

    case PROVISION_RESULT_REACTIVATED:
        ESP_LOGI(TAG, "Reactivated: credential %s is back", result->credential_id);
        fb     = feedback_type_t::PEU_RESULT_SUCCESS;
        screen = peu_screen_t::DONE;
        break;

    case PROVISION_RESULT_PENDING_CREATED:
        /* An old server that still runs the unsponsored capture path. */
        ESP_LOGI(TAG, "Capture accepted, pending admin approval (credential_id=%s)",
                 result->credential_id);
        fb     = feedback_type_t::PEU_RESULT_PENDING;
        screen = peu_screen_t::PENDING;
        break;

    case PROVISION_RESULT_DUPLICATE_ACTIVE:
    case PROVISION_RESULT_DUPLICATE_INACTIVE:
    case PROVISION_RESULT_DUPLICATE_PENDING:
        ESP_LOGW(TAG, "Provisioning DUPLICATE — detail=%s", result->detail);
        fb     = feedback_type_t::PEU_RESULT_DUPLICATE;
        screen = peu_screen_t::DUPLICATE;
        break;

    case PROVISION_RESULT_UNAUTHORIZED:
    case PROVISION_RESULT_SPONSOR_NOT_ACTIVE:
    case PROVISION_RESULT_NOT_REACTIVATABLE:
        ESP_LOGW(TAG, "Provisioning refused (%d) — detail=%s", (int)result->reason, result->detail);
        fb     = feedback_type_t::PEU_RESULT_UNAUTHORIZED;
        screen = result->reason == PROVISION_RESULT_SPONSOR_NOT_ACTIVE ? peu_screen_t::NOT_SPONSOR
                                                                       : peu_screen_t::REFUSED;
        break;

    case PROVISION_RESULT_NOT_COMMISSIONED:
        ESP_LOGW(TAG, "Provisioning refused: the server does not know this PEU");
        fb     = feedback_type_t::PEU_RESULT_UNAUTHORIZED;
        screen = peu_screen_t::NOT_SET_UP;
        break;

    case PROVISION_RESULT_DOORS_CHANGED:
        /* The sponsor's doors changed between the picker and the send. */
        ESP_LOGW(TAG, "Provisioning refused: the sponsor's doors changed");
        fb     = feedback_type_t::PEU_RESULT_ERROR;
        screen = peu_screen_t::DOORS_CHANGED;
        break;

    default:
        screen = peu_screen_t::SERVER_ERROR;
        ESP_LOGE(TAG, "Provisioning comm error — detail=%s", result->detail);
        fb = feedback_type_t::PEU_RESULT_ERROR;
        break;
    }

    enter_result(fb, screen);
}

/* ── State transitions ────────────────────────────────────────────────────── */

void ProvisioningFSM::enter_initial_state()
{
    // Idle if arm button present, Armed otherwise.
    if (m_has_arm) {
        enter_idle();
    } else {
        enter_armed();
    }
}

void ProvisioningFSM::enter_sleep()
{
    m_state       = PEU_STATE_SLEEP;
    m_deadline_ms = 0;
    if (m_has_feedback) {
        m_feedback->indicate(feedback_type_t::NONE);
    }
    m_screen.off();
    ESP_LOGI(TAG, "FSM → SLEEP");
}

void ProvisioningFSM::enter_idle()
{
    forget_cards();
    m_state       = PEU_STATE_IDLE;
    m_deadline_ms = m_clock->now_ms() + CONFIG_PORTUNUS_IDLE_TIMEOUT_MS;
    if (m_has_feedback) {
        m_feedback->indicate(feedback_type_t::PEU_IDLE);
    }
    m_screen.show(peu_screen_t::IDLE);
    ESP_LOGI(TAG, "FSM → IDLE (idle_timeout=%dms)", CONFIG_PORTUNUS_IDLE_TIMEOUT_MS);
}

void ProvisioningFSM::enter_armed()
{
    forget_cards();
    m_state       = PEU_STATE_ARMED;
    m_deadline_ms = m_clock->now_ms() + CONFIG_PORTUNUS_ARM_TIMEOUT_MS;
    if (m_has_feedback) {
        m_feedback->indicate(feedback_type_t::PEU_ARMED_CAPTURE);
    }
    m_screen.show(peu_screen_t::ARMED);
    ESP_LOGI(TAG, "FSM → ARMED  arm_timeout=%dms", CONFIG_PORTUNUS_ARM_TIMEOUT_MS);
}

void ProvisioningFSM::enter_load_doors()
{
    if (!publish_sponsor_doors_request()) {
        ESP_LOGE(TAG, "Door list request not published (event bus full)");
        forget_cards();
        enter_result(feedback_type_t::PEU_RESULT_ERROR, peu_screen_t::SERVER_ERROR);
        return;
    }
    m_state = PEU_STATE_LOAD_DOORS;
    /* As for a capture: the request may be dropped or never answered. */
    m_deadline_ms = m_clock->now_ms() + CONFIG_PORTUNUS_PROVISION_TIMEOUT_MS;
    if (m_has_feedback) {
        m_feedback->indicate(feedback_type_t::CARD_READ);
    }
    m_screen.show(peu_screen_t::LOADING);
    ESP_LOGI(TAG, "FSM → LOAD_DOORS (request %" PRIu32 ")", m_doors_seq);
}

void ProvisioningFSM::enter_select_doors()
{
    m_picker.reset(m_doors.count);
    m_state       = PEU_STATE_SELECT_DOORS;
    m_deadline_ms = m_clock->now_ms() + CONFIG_PORTUNUS_PICKER_TIMEOUT_MS;
    if (m_has_feedback) {
        m_feedback->indicate(feedback_type_t::PEU_AWAIT_NEW_CARD);
    }
    m_screen.show_picker(m_picker, m_doors);
    ESP_LOGI(TAG, "FSM → SELECT_DOORS (picker_timeout=%dms)", CONFIG_PORTUNUS_PICKER_TIMEOUT_MS);
}

void ProvisioningFSM::enter_await_new_card()
{
    m_state       = PEU_STATE_AWAIT_NEW_CARD;
    m_deadline_ms = m_clock->now_ms() + CONFIG_PORTUNUS_ARM_TIMEOUT_MS;
    if (m_has_feedback) {
        m_feedback->indicate(feedback_type_t::PEU_AWAIT_NEW_CARD);
    }
    m_screen.show(peu_screen_t::NEW_CARD);
    ESP_LOGI(TAG, "FSM → AWAIT_NEW_CARD");
}

void ProvisioningFSM::enter_await_confirm()
{
    m_state       = PEU_STATE_AWAIT_CONFIRM;
    m_deadline_ms = m_clock->now_ms() + CONFIG_PORTUNUS_ARM_TIMEOUT_MS;
    if (m_has_feedback) {
        m_feedback->indicate(feedback_type_t::PEU_AWAIT_CONFIRM);
    }
    m_screen.show(peu_screen_t::CONFIRM);
    ESP_LOGI(TAG, "FSM → AWAIT_CONFIRM (sponsor scans again to send)");
}

void ProvisioningFSM::cancel_flow()
{
    forget_cards();
    if (m_has_arm) {
        enter_idle();
    } else {
        enter_armed(); // no button: reset, don't go idle
    }
}

void ProvisioningFSM::enter_result(feedback_type_t fb, peu_screen_t screen)
{
    m_state       = PEU_STATE_RESULT;
    m_deadline_ms = m_clock->now_ms() + CONFIG_PORTUNUS_RESULT_DISPLAY_MS;
    if (m_has_feedback) {
        m_feedback->indicate(fb);
    }
    m_screen.show(screen);
    ESP_LOGI(TAG, "FSM → RESULT (display=%dms)", CONFIG_PORTUNUS_RESULT_DISPLAY_MS);
}

void ProvisioningFSM::enter_idle_after_result()
{
    if (m_has_arm) {
        enter_idle();
    } else {
        enter_armed();
    }
}

/* ── Request helpers ──────────────────────────────────────────────────────── */

bool ProvisioningFSM::same_card(const credential_t &a, const credential_t &b)
{
    return a.uid_len == b.uid_len && a.uid_len > 0 && a.uid_len <= CREDENTIAL_UID_MAX_LEN &&
           memcmp(a.uid, b.uid, a.uid_len) == 0;
}

void ProvisioningFSM::forget_cards()
{
    m_sponsor  = credential_t{};
    m_new_card = credential_t{};
    m_has_pick = false;
    m_picker.reset(0);
    m_doors = door_list_t{};
}

bool ProvisioningFSM::publish_sponsor_doors_request()
{
    portunus_event_t evt;
    memset(&evt, 0, sizeof(evt));
    evt.id = EVENT_SPONSOR_DOORS_REQUEST;
    event_sponsor_doors_request_t &req = evt.payload.sponsor_doors_request;

    size_t n = m_sponsor.uid_len;
    if (n > sizeof(req.sponsor_uid)) {
        n = sizeof(req.sponsor_uid);
    }
    memcpy(req.sponsor_uid, m_sponsor.uid, n);
    req.sponsor_uid_len = (uint8_t)n;
    req.seq             = ++m_doors_seq;
    return event_bus_publish(&evt) == PORTUNUS_OK;
}

bool ProvisioningFSM::publish_sponsor_request()
{
    portunus_event_t evt;
    memset(&evt, 0, sizeof(evt));
    evt.id = EVENT_PROVISION_REQUEST;
    event_provision_request_t &req = evt.payload.provision_request;

    size_t uid_n = m_new_card.uid_len;
    if (uid_n > sizeof(req.credential_uid)) {
        uid_n = sizeof(req.credential_uid);
    }
    memcpy(req.credential_uid, m_new_card.uid, uid_n);
    req.credential_uid_len = (uint8_t)uid_n;

    size_t sponsor_n = m_sponsor.uid_len;
    if (sponsor_n > sizeof(req.sponsor_uid)) {
        sponsor_n = sizeof(req.sponsor_uid);
    }
    memcpy(req.sponsor_uid, m_sponsor.uid, sponsor_n);
    req.sponsor_uid_len = (uint8_t)sponsor_n;

    if (m_has_pick) {
        req.has_pick  = true;
        req.door_mask = m_picker.mask();
        static_assert(sizeof(req.doors_digest) == sizeof(m_doors.digest), "digest size");
        memcpy(req.doors_digest, m_doors.digest, sizeof(req.doors_digest));
    }

    /* The request owns the cards and the pick now; forget them here. */
    forget_cards();
    return event_bus_publish(&evt) == PORTUNUS_OK;
}
