/**
 * @file provisioning_fsm.h
 * @brief PEU (Provisioning & Enrollment Unit) sponsor-flow FSM.
 *
 * A sponsor (an active credential) brings in a new card, or brings back one
 * that went inactive from no recent scans (docs/credential_model_plan.md):
 *
 *  SLEEP ─(arm)─► IDLE ─(arm)─► ARMED ─(sponsor card)─► AWAIT_NEW_CARD
 *    ▲             │   (waiting for the sponsor)                 │
 *    └─(idle t/o)──┘                                      (new card;
 *                                                  the sponsor's own is ignored)
 *                                                                │
 *                     CAPTURE_SEND ◄─(sponsor card again)── AWAIT_CONFIRM
 *                          │                                     │
 *                (server answer, or error            (any other card: cancelled)
 *                 after PROVISION_TIMEOUT_MS)                    │
 *                          ▼                                     ▼
 *                       RESULT ──(result timer)──► IDLE (or ARMED with no arm button)
 *
 * The arm button starts the flow from IDLE and cancels it from ARMED,
 * AWAIT_NEW_CARD or AWAIT_CONFIRM. Each waiting step times out after
 * CONFIG_PORTUNUS_ARM_TIMEOUT_MS and forgets the cards it read.
 *
 * With a door picker (an IDisplay and an ITouch, audit Q12), the sponsor's
 * scan first fetches the doors they hold, and the sponsor ticks the ones to
 * hand on before the new card is scanned:
 *
 *   ARMED ─(sponsor card)─► LOAD_DOORS ─(signed list)─► SELECT_DOORS ─(Next)─► AWAIT_NEW_CARD
 *
 * Cancel, the arm button, or a timeout abandons it. The request then carries
 * the ticked rows and the list's digest; the server refuses with
 * DOORS_CHANGED if the sponsor's doors changed meanwhile. Without a picker
 * every door the sponsor holds is copied, as before.
 *
 * When no IArm is wired (CONFIG_PORTUNUS_ENABLE_ARM_BUTTON=n):
 *   FSM boots directly into ARMED and returns there after every result or
 *   timeout. Sleep/Idle states are never entered; only timeouts cancel.
 */

#pragma once

#include "door_list.hpp"
#include "door_picker.hpp"
#include "event_types.hpp"
#include "i_arm.hpp"
#include "i_clock.hpp"
#include "i_credential_reader.hpp"
#include "i_display.hpp"
#include "i_feedback.hpp"
#include "i_touch.hpp"
#include "peu_screen.hpp"
#include "portunus_types.hpp"

#include "queue_pressure.hpp"

#include <atomic>

#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "freertos/queue.h"
#include "freertos/semphr.h"

/** @brief PEU FSM state. */
typedef enum {
    PEU_STATE_SLEEP,         /**< Inactive: credential polling stopped, LED off */
    PEU_STATE_IDLE,          /**< Awake, waiting for arm button */
    PEU_STATE_ARMED,         /**< Armed: waiting for the sponsor's card */
    PEU_STATE_CAPTURE_SEND,  /**< Request sent, awaiting the server's answer */
    PEU_STATE_RESULT,        /**< Showing result feedback before returning to Idle */
    PEU_STATE_AWAIT_NEW_CARD,  /**< Sponsor scanned: waiting for the new card */
    PEU_STATE_AWAIT_CONFIRM, /**< New card scanned: waiting for the sponsor to scan again */
    PEU_STATE_LOAD_DOORS,    /**< Sponsor scanned: fetching their doors for the picker */
    PEU_STATE_SELECT_DOORS,  /**< The sponsor ticks the doors to hand on */
} peu_state_t;

/**
 * @brief PEU Provisioning & Enrollment Unit FSM.
 *
 * Sponsor flow: the sponsor scans, the new card scans, the sponsor scans again
 * to confirm, and one request carrying both cards goes to the server.
 *
 * Requires a credential reader; feedback and arm-button are optional
 * (nullptr = absent = degrade gracefully, not crash).
 */
class ProvisioningFSM {
public:
    /** Event ids start() subscribes to. Public so main.cpp can check the
     *  event bus subscriber budget at compile time (COMP-01). */
    static constexpr portunus_event_id_t kSubscribedEvents[] = {
        EVENT_PROVISION_SUCCESS,    EVENT_PROVISION_FAILED,
        EVENT_CREDENTIAL_READ,      EVENT_ARM_REQUESTED,
        EVENT_SPONSOR_DOORS_RESULT, EVENT_TOUCH_TAP,
    };

    /**
     * @param reader    Credential reader (must not be nullptr).
     * @param feedback  Feedback LED (nullptr disables indication).
     * @param arm       Arm button driver (nullptr → always-armed mode).
     * @param display   Screen (nullptr: LED only, no picker).
     * @param touch     Touch panel over the screen (nullptr: no picker; the
     *                  sponsor hands on every door they hold).
     */
    ProvisioningFSM(ICredentialReader *reader, IFeedback *feedback, IArm *arm,
                    IClock *clock, IDisplay *display = nullptr, ITouch *touch = nullptr);

    /** @brief Initialise hardware and create FreeRTOS primitives. */
    portunus_err_t init();

    /** @brief Start FSM task and poll task.  Call after init() and event_bus_init(). */
    portunus_err_t start();

    /**
     * @brief Stop the FSM (D-T9): remove its event bus subscriptions, stop
     *        both tasks after what each is doing, and turn the LED off.
     *        The FSM can be started again. A no-op if not running.
     *
     * @return PORTUNUS_OK once stopped (or if not running), or
     *         PORTUNUS_ERR_TIMEOUT if a task did not stop in time; call
     *         stop() again.
     */
    portunus_err_t stop();

    /** Stops the FSM (see stop()) and frees its queue. */
    ~ProvisioningFSM();

    ProvisioningFSM(const ProvisioningFSM &)            = delete;
    ProvisioningFSM &operator=(const ProvisioningFSM &) = delete;

    /** @brief Current FSM state (for diagnostics / tests). */
    peu_state_t state() const { return m_state; }

private:
    /* ── Injected dependencies ────────────────────────────────────────────── */
    ICredentialReader *m_reader;
    IFeedback         *m_feedback;
    IArm              *m_arm;
    IClock            *m_clock;
    IDisplay          *m_display;
    ITouch            *m_touch;

    /* ── Capability flags ─────────────────────────────────────────────────── */
    bool m_has_reader   = false;
    bool m_has_feedback = false;
    bool m_has_arm      = false;
    bool m_has_network  = false;
    bool m_has_display  = false;
    bool m_has_picker   = false;   /**< display and touch both work */

    /* ── FSM state ────────────────────────────────────────────────────────── */
    /* Written by the FSM task, read by the poll task (it reads cards only
     * while ARMED): atomic (F15). */
    std::atomic<peu_state_t> m_state{PEU_STATE_IDLE};
    int64_t      m_deadline_ms = 0;   /**< Multipurpose timeout (idle/arm/capture/result); 0 = none */
    credential_t m_sponsor{};         /**< Sponsor card read in ARMED; FSM task only */
    credential_t m_new_card{};        /**< New card read in AWAIT_NEW_CARD; FSM task only */

    /* ── Door picker (FSM task only, except m_tap: poll task) ─────────────── */
    PeuScreen   m_screen;
    DoorPicker  m_picker;
    door_list_t m_doors{};            /**< The list the picker shows */
    uint32_t    m_doors_seq = 0;      /**< Numbers door list requests */
    bool        m_has_pick  = false;  /**< The sponsor pressed Next */
    TapDetector m_tap;                /**< Poll task only */
    int64_t     m_last_arm_poll_ms = 0; /**< Poll task only */
    /* Events lost to a full FSM queue (bus dispatcher) or a failed publish
     * from the poll task: atomic. Checked by the FSM task (D-T5). */
    std::atomic<uint32_t> m_dropped{0};
    uint32_t              m_dropped_seen = 0;   /**< FSM task only */
    queue_pressure_t      m_queue_pressure;     /**< FSM task only */

    /* ── FreeRTOS handles ─────────────────────────────────────────────────── */
    TaskHandle_t  m_fsm_task_handle  = nullptr;
    TaskHandle_t  m_poll_task_handle = nullptr;
    QueueHandle_t m_event_queue      = nullptr;

    /* ── Cooperative shutdown (D-T9) ──────────────────────────────────────── */
    std::atomic<bool> m_stop_requested{false};
    SemaphoreHandle_t m_fsm_exited  = nullptr;
    SemaphoreHandle_t m_poll_exited = nullptr;
    bool              m_subscribed  = false;

    /* ── Task entry points ────────────────────────────────────────────────── */
    static void fsm_task_entry(void *arg);
    static void poll_task_entry(void *arg);

    /* ── FSM loop and dispatch ────────────────────────────────────────────── */
    void run();
    void poll();
    void process_event(const portunus_event_t &event);
    bool receive_and_process(TickType_t timeout);  /**< run() step 1 */
    void check_dropped_events();
    void check_timeout();

    /* ── Event handlers ───────────────────────────────────────────────────── */
    void handle_arm_requested();
    void handle_credential_read(const event_credential_read_t *cred);
    void handle_provision_result(const event_provision_result_t *result);
    void handle_sponsor_doors_result(const event_sponsor_doors_result_t *result);
    void handle_touch_tap(const event_touch_tap_t *tap);

    /* ── State transitions ────────────────────────────────────────────────── */
    void enter_initial_state();     /**< Idle if arm present, Armed if not (start()) */
    void enter_sleep();
    void enter_idle();
    void enter_armed();
    void enter_await_new_card();
    void enter_await_confirm();
    void enter_load_doors();
    void enter_select_doors();
    void cancel_flow();             /**< → Idle if arm present, → Armed if not; forgets the cards */
    void enter_result(feedback_type_t fb, peu_screen_t screen);
    void enter_idle_after_result(); /**< → Idle if arm present, → Armed if not */

    /* ── Request helpers ──────────────────────────────────────────────────── */
    bool publish_sponsor_request();
    bool publish_sponsor_doors_request();
    void forget_cards();            /**< Clears both cards and any door pick */
    void poll_touch();              /**< Poll task: taps while the picker shows */
    static bool same_card(const credential_t &a, const credential_t &b);

    /* ── Event bus bridge ─────────────────────────────────────────────────── */
    static void on_event_bus_event(const portunus_event_t *event, void *ctx);

    /* Test-only: drives the FSM synchronously without starting tasks. */
    friend class ProvisioningFSMTestFixture;
};
