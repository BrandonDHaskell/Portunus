/* Component tier, provisioning console (PEU) variant: ESP-IDF linux target.
 *
 * Built from the same app with sdkconfig.defaults.peu layered on, which
 * selects CONFIG_PORTUNUS_MODULE_TYPE_PROVISIONING_CONSOLE; main/CMakeLists.txt
 * then compiles this file instead of test_main.cpp. Always uses the fake
 * event bus.
 *
 * The FSM is driven via ProvisioningFSMTestFixture (friend class declared in
 * provisioning_fsm.hpp) without starting FreeRTOS tasks: init() sets the
 * capability flags and creates the queue, the fixture enters the state
 * start() would, and tests inject events and tick timeouts under FakeClock.
 */

#include "unity.h"
#include "provisioning_fsm.hpp"
#include "event_bus.hpp"
#include "error_codes.hpp"
#include "door_list.hpp"
#include "door_picker.hpp"
#include "event_types.hpp"
#include "sdkconfig.h"

#include "../support/fake_arm.hpp"
#include "../support/fake_clock.hpp"
#include "../support/fake_credential_reader.hpp"
#include "../support/fake_display.hpp"
#include "../support/fake_feedback.hpp"
#include "../support/fake_touch.hpp"
#include "../support/provisioning_fsm_test_fixture.hpp"
#include "../components/event_bus/include/event_bus_fake.hpp"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include <iterator>

static constexpr int64_t IDLE_MS    = CONFIG_PORTUNUS_IDLE_TIMEOUT_MS;
static constexpr int64_t ARM_MS     = CONFIG_PORTUNUS_ARM_TIMEOUT_MS;
static constexpr int64_t RESULT_MS  = CONFIG_PORTUNUS_RESULT_DISPLAY_MS;
static constexpr int64_t PROV_MS    = CONFIG_PORTUNUS_PROVISION_TIMEOUT_MS;
static constexpr int64_t PICK_MS    = CONFIG_PORTUNUS_PICKER_TIMEOUT_MS;
static constexpr int64_t T_START    = 1000;

void setUp(void) {
    event_bus_fake_reset();
    event_bus_init();
    door_list_clear();
}

void tearDown(void) {}

/* ── Rig and event helpers ────────────────────────────────────────────────── */

/* One PEU with fakes. with_arm=false wires no button (always-armed mode). */
struct Rig {
    FakeCredentialReader       reader;
    FakeFeedback               feedback;
    FakeArm                    arm;
    FakeClock                  clock;
    ProvisioningFSM            fsm;
    ProvisioningFSMTestFixture fix;

    explicit Rig(bool with_arm)
        : fsm(&reader, &feedback, with_arm ? &arm : nullptr, &clock), fix(fsm) {
        clock.set(T_START);
    }

    /* init() then the state start() enters. */
    void start() {
        TEST_ASSERT_EQUAL(PORTUNUS_OK, fsm.init());
        fix.enter_initial_state();
    }
};

static portunus_event_t make_arm(void) {
    portunus_event_t e;
    memset(&e, 0, sizeof(e));
    e.id = EVENT_ARM_REQUESTED;
    return e;
}

static const uint8_t UID7[]    = {0x04, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66}; /* the new card */
static const uint8_t SPONSOR[] = {0x04, 0x5A, 0x5A, 0x01};                   /* the sponsor */
static const uint8_t OTHER[]   = {0x04, 0x0B, 0x0B, 0x0B};

static portunus_event_t make_card(const uint8_t *uid = UID7, uint8_t len = sizeof UID7) {
    portunus_event_t e;
    memset(&e, 0, sizeof(e));
    e.id = EVENT_CREDENTIAL_READ;
    const size_t n = len < sizeof e.payload.credential_read.credential.uid
                         ? len : sizeof e.payload.credential_read.credential.uid;
    memcpy(e.payload.credential_read.credential.uid, uid, n);
    e.payload.credential_read.credential.uid_len = len;
    return e;
}

static portunus_event_t make_result(int reason) {
    portunus_event_t e;
    memset(&e, 0, sizeof(e));
    e.id = (reason == PROVISION_RESULT_ENROLLED || reason == PROVISION_RESULT_REACTIVATED ||
            reason == PROVISION_RESULT_PENDING_CREATED)
               ? EVENT_PROVISION_SUCCESS
               : EVENT_PROVISION_FAILED;
    e.payload.provision_result.reason = static_cast<provision_result_reason_t>(reason);
    return e;
}

static portunus_event_t sponsor_card(void) { return make_card(SPONSOR, sizeof SPONSOR); }

/* Rig through the sponsor's and the new card's scans: now in AWAIT_CONFIRM. */
static void to_await_confirm(Rig &r) {
    if (r.fsm.state() != PEU_STATE_ARMED) r.fix.inject(make_arm());
    TEST_ASSERT_EQUAL(PEU_STATE_ARMED, r.fsm.state());
    r.fix.inject(sponsor_card());
    TEST_ASSERT_EQUAL(PEU_STATE_AWAIT_NEW_CARD, r.fsm.state());
    r.fix.inject(make_card());
    TEST_ASSERT_EQUAL(PEU_STATE_AWAIT_CONFIRM, r.fsm.state());
}

/* The whole sponsor flow, confirmed: now in CAPTURE_SEND. */
static void to_capture_send(Rig &r) {
    to_await_confirm(r);
    r.fix.inject(sponsor_card());
    TEST_ASSERT_EQUAL(PEU_STATE_CAPTURE_SEND, r.fsm.state());
}

/* ── Door picker rig and helpers (audit Q12) ──────────────────────────────── */

/* A PEU with a screen and touch panel, and no arm button unless asked. */
struct PickerRig {
    FakeCredentialReader       reader;
    FakeFeedback               feedback;
    FakeArm                    arm;
    FakeClock                  clock;
    FakeDisplay                display;
    FakeTouch                  touch;
    ProvisioningFSM            fsm;
    ProvisioningFSMTestFixture fix;

    explicit PickerRig(bool with_arm = false)
        : fsm(&reader, &feedback, with_arm ? &arm : nullptr, &clock, &display, &touch), fix(fsm) {
        clock.set(T_START);
    }

    void start() {
        TEST_ASSERT_EQUAL(PORTUNUS_OK, fsm.init());
        fix.enter_initial_state();
    }
};

static const uint8_t DIGEST[16] = {0xd1, 0xd2, 0xd3, 0xd4, 0xd5, 0xd6, 0xd7, 0xd8,
                                   0xd9, 0xda, 0xdb, 0xdc, 0xdd, 0xde, 0xdf, 0xe0};

/* The last door list request published, which the test then answers. */
static event_sponsor_doors_request_t last_doors_request(void) {
    event_sponsor_doors_request_t out{};
    portunus_event_t e;
    for (size_t i = 0; event_bus_fake_copy(i, &e); ++i) {
        if (e.id == EVENT_SPONSOR_DOORS_REQUEST) out = e.payload.sponsor_doors_request;
    }
    return out;
}

static portunus_event_t doors_result(uint32_t seq, sponsor_doors_result_reason_t reason, uint8_t count) {
    portunus_event_t e;
    memset(&e, 0, sizeof e);
    e.id = EVENT_SPONSOR_DOORS_RESULT;
    e.payload.sponsor_doors_result.seq    = seq;
    e.payload.sponsor_doors_result.reason = reason;
    e.payload.sponsor_doors_result.count  = count;
    return e;
}

/* What server_comm does for a good reply: the list in the slot, then OK. */
template <typename R>
static void answer_doors(R &r, uint8_t count) {
    const uint32_t seq = last_doors_request().seq;
    door_list_t list{};
    list.seq   = seq;
    list.count = count;
    memcpy(list.digest, DIGEST, sizeof DIGEST);
    for (uint8_t i = 0; i < count; ++i) snprintf(list.names[i], sizeof list.names[i], "Door %u", i);
    door_list_put(list);
    r.fix.inject(doors_result(seq, SPONSOR_DOORS_RESULT_OK, count));
}

static portunus_event_t tap(uint16_t x, uint16_t y) {
    portunus_event_t e;
    memset(&e, 0, sizeof e);
    e.id = EVENT_TOUCH_TAP;
    e.payload.touch_tap.x = x;
    e.payload.touch_tap.y = y;
    return e;
}

static portunus_event_t tap_row(uint8_t row) {
    return tap(100, static_cast<uint16_t>(picker_layout::kHeaderH + row * picker_layout::kRowH + 10));
}

static portunus_event_t tap_button(picker_button_t b) {
    return tap(static_cast<uint16_t>(static_cast<int>(b) * picker_layout::kButtonW + 20),
               static_cast<uint16_t>(picker_layout::kButtonsY + 10));
}

static const portunus_event_t *find_event(portunus_event_id_t id) {
    for (size_t i = 0; i < event_bus_fake_count(); ++i) {
        const portunus_event_t *e = event_bus_fake_at(i);
        if (e != nullptr && e->id == id) return e;
    }
    return nullptr;
}

/* ── Tests ────────────────────────────────────────────────────────────────── */

/* PEU-01: the reader is mandatory; a missing or failing one fails init. */
void test_init_requires_working_reader(void) {
    FakeFeedback feedback;
    FakeClock    clock;

    ProvisioningFSM no_reader(nullptr, &feedback, nullptr, &clock);
    TEST_ASSERT_NOT_EQUAL(PORTUNUS_OK, no_reader.init());

    FakeCredentialReader bad;
    bad.init_result = PORTUNUS_ERR_DEVICE_NOT_FOUND;
    ProvisioningFSM failing(&bad, &feedback, nullptr, &clock);
    TEST_ASSERT_EQUAL(PORTUNUS_ERR_DEVICE_NOT_FOUND, failing.init());

    FakeCredentialReader good;
    ProvisioningFSM ok(&good, &feedback, nullptr, &clock);
    TEST_ASSERT_EQUAL(PORTUNUS_OK, ok.init());
}

/* PEU-02: with an arm button the PEU starts IDLE, without one (or with one
 * that fails init) it starts ARMED, each with its deadline and feedback. */
void test_initial_state_depends_on_arm(void) {
    Rig with(true);
    with.start();
    TEST_ASSERT_TRUE(with.fix.has_arm());
    TEST_ASSERT_EQUAL(PEU_STATE_IDLE, with.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_IDLE, with.feedback.last());
    TEST_ASSERT_EQUAL_INT64(T_START + IDLE_MS, with.fix.deadline());

    Rig without(false);
    without.start();
    TEST_ASSERT_EQUAL(PEU_STATE_ARMED, without.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_ARMED_CAPTURE, without.feedback.last());
    TEST_ASSERT_EQUAL_INT64(T_START + ARM_MS, without.fix.deadline());

    Rig broken(true);
    broken.arm.init_result = PORTUNUS_ERR_GPIO_INIT;
    broken.start();
    TEST_ASSERT_FALSE(broken.fix.has_arm());
    TEST_ASSERT_EQUAL(PEU_STATE_ARMED, broken.fsm.state());
}

/* PEU-03: the arm button wakes from SLEEP, arms from IDLE, cancels from ARMED. */
void test_arm_button_cycle(void) {
    Rig r(true);
    r.start();
    r.clock.advance(IDLE_MS);
    r.fix.tick_timeout();
    TEST_ASSERT_EQUAL(PEU_STATE_SLEEP, r.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::NONE, r.feedback.last());

    r.fix.inject(make_arm());
    TEST_ASSERT_EQUAL(PEU_STATE_IDLE, r.fsm.state());
    r.fix.inject(make_arm());
    TEST_ASSERT_EQUAL(PEU_STATE_ARMED, r.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_ARMED_CAPTURE, r.feedback.last());
    r.fix.inject(make_arm());
    TEST_ASSERT_EQUAL(PEU_STATE_IDLE, r.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_IDLE, r.feedback.last());
}

/* PEU-04: the arm button is ignored while a capture is in flight and while
 * the result is shown. */
void test_arm_ignored_in_capture_send_and_result(void) {
    Rig r(true);
    r.start();
    to_capture_send(r);
    r.feedback.reset();
    r.fix.inject(make_arm());
    TEST_ASSERT_EQUAL(PEU_STATE_CAPTURE_SEND, r.fsm.state());
    TEST_ASSERT_TRUE(r.feedback.indications.empty());

    r.fix.inject(make_result(PROVISION_RESULT_PENDING_CREATED));
    TEST_ASSERT_EQUAL(PEU_STATE_RESULT, r.fsm.state());
    r.feedback.reset();
    r.fix.inject(make_arm());
    TEST_ASSERT_EQUAL(PEU_STATE_RESULT, r.fsm.state());
    TEST_ASSERT_TRUE(r.feedback.indications.empty());
}

/* PEU-05: sponsor, new card, sponsor again: exactly one PROVISION_REQUEST
 * carrying both raw UIDs, then CAPTURE_SEND showing CARD_READ. Each step
 * shows its own feedback and publishes nothing. */
void test_sponsor_flow_publishes_one_request(void) {
    Rig r(false);
    r.start();
    r.fix.inject(sponsor_card());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_AWAIT_NEW_CARD, r.feedback.last());
    TEST_ASSERT_EQUAL_INT64(r.clock.now_ms() + ARM_MS, r.fix.deadline());
    r.fix.inject(make_card());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_AWAIT_CONFIRM, r.feedback.last());
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_count_of(EVENT_PROVISION_REQUEST));
    r.fix.inject(sponsor_card());

    TEST_ASSERT_EQUAL(PEU_STATE_CAPTURE_SEND, r.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::CARD_READ, r.feedback.last());
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_count_of(EVENT_PROVISION_REQUEST));
    const portunus_event_t *req = event_bus_fake_at(0);
    TEST_ASSERT_NOT_NULL(req);
    TEST_ASSERT_EQUAL(EVENT_PROVISION_REQUEST, req->id);
    TEST_ASSERT_EQUAL_UINT8(sizeof UID7, req->payload.provision_request.credential_uid_len);
    TEST_ASSERT_EQUAL_HEX8_ARRAY(UID7, req->payload.provision_request.credential_uid, sizeof UID7);
    TEST_ASSERT_EQUAL_UINT8(sizeof SPONSOR, req->payload.provision_request.sponsor_uid_len);
    TEST_ASSERT_EQUAL_HEX8_ARRAY(SPONSOR, req->payload.provision_request.sponsor_uid, sizeof SPONSOR);
}

/* PEU-16: the sponsor's own card at the new-card step is not the new card: the
 * PEU keeps waiting. Another card at the confirm step cancels, with its own
 * feedback, and sends nothing. */
void test_same_card_and_wrong_confirm(void) {
    Rig r(true);
    r.start();
    r.fix.inject(make_arm());
    r.fix.inject(sponsor_card());
    r.fix.inject(sponsor_card());
    TEST_ASSERT_EQUAL(PEU_STATE_AWAIT_NEW_CARD, r.fsm.state());

    r.fix.inject(make_card());
    TEST_ASSERT_EQUAL(PEU_STATE_AWAIT_CONFIRM, r.fsm.state());
    r.fix.inject(make_card(OTHER, sizeof OTHER));
    TEST_ASSERT_EQUAL(PEU_STATE_RESULT, r.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_RESULT_CANCELLED, r.feedback.last());
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_count_of(EVENT_PROVISION_REQUEST));

    /* The new card scanning again at confirm also cancels: only the sponsor confirms. */
    r.clock.advance(RESULT_MS);
    r.fix.tick_timeout();
    to_await_confirm(r);
    r.fix.inject(make_card());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_RESULT_CANCELLED, r.feedback.last());
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_count_of(EVENT_PROVISION_REQUEST));
}

/* PEU-17: the arm button cancels from every waiting step and the cards are
 * forgotten: the next flow starts again from the sponsor. */
void test_arm_cancels_every_waiting_step(void) {
    for (const peu_state_t at : {PEU_STATE_ARMED, PEU_STATE_AWAIT_NEW_CARD, PEU_STATE_AWAIT_CONFIRM}) {
        Rig r(true);
        r.start();
        r.fix.inject(make_arm());
        if (at != PEU_STATE_ARMED) r.fix.inject(sponsor_card());
        if (at == PEU_STATE_AWAIT_CONFIRM) r.fix.inject(make_card());
        TEST_ASSERT_EQUAL(at, r.fsm.state());
        r.fix.inject(make_arm());
        TEST_ASSERT_EQUAL(PEU_STATE_IDLE, r.fsm.state());

        r.fix.inject(make_arm());
        r.fix.inject(make_card());          /* the new card is now taken as a sponsor's */
        TEST_ASSERT_EQUAL(PEU_STATE_AWAIT_NEW_CARD, r.fsm.state());
        TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_count_of(EVENT_PROVISION_REQUEST));
    }
}

/* PEU-18: each waiting step times out after ARM_TIMEOUT_MS: to IDLE with a
 * button, back to waiting for the sponsor without one. */
void test_waiting_steps_time_out(void) {
    for (const bool with_arm : {true, false}) {
        for (const int step : {1, 2}) {
            Rig r(with_arm);
            r.start();
            if (with_arm) r.fix.inject(make_arm());
            r.fix.inject(sponsor_card());
            if (step == 2) r.fix.inject(make_card());
            r.clock.advance(ARM_MS - 1);
            r.fix.tick_timeout();
            TEST_ASSERT_EQUAL(step == 1 ? PEU_STATE_AWAIT_NEW_CARD : PEU_STATE_AWAIT_CONFIRM, r.fsm.state());
            r.clock.advance(1);
            r.fix.tick_timeout();
            TEST_ASSERT_EQUAL(with_arm ? PEU_STATE_IDLE : PEU_STATE_ARMED, r.fsm.state());
        }
    }
}

/* PEU-06: a card outside the waiting steps publishes nothing and changes
 * nothing. */
void test_card_outside_armed_publishes_nothing(void) {
    Rig r(true);
    r.start();                                    /* IDLE */
    r.fix.inject(make_card());
    TEST_ASSERT_EQUAL(PEU_STATE_IDLE, r.fsm.state());

    r.clock.advance(IDLE_MS);
    r.fix.tick_timeout();                         /* SLEEP */
    r.fix.inject(make_card());
    TEST_ASSERT_EQUAL(PEU_STATE_SLEEP, r.fsm.state());
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_count_of(EVENT_PROVISION_REQUEST));

    r.fix.inject(make_arm());
    to_capture_send(r);                           /* one request */
    r.fix.inject(make_card());                    /* second card while sending */
    TEST_ASSERT_EQUAL(PEU_STATE_CAPTURE_SEND, r.fsm.state());
    r.fix.inject(make_result(PROVISION_RESULT_ENROLLED));
    r.fix.inject(make_card());                    /* card while showing the result */
    TEST_ASSERT_EQUAL(PEU_STATE_RESULT, r.fsm.state());
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_count_of(EVENT_PROVISION_REQUEST));
}

/* PEU-07: every result reason, the two reserved values and an unknown one,
 * map to the documented feedback. Anything unrecognised is an error. */
void test_result_reason_mapping(void) {
    const struct { int reason; feedback_type_t fb; } cases[] = {
        {PROVISION_RESULT_ENROLLED,           feedback_type_t::PEU_RESULT_SUCCESS},
        {PROVISION_RESULT_REACTIVATED,        feedback_type_t::PEU_RESULT_SUCCESS},
        {PROVISION_RESULT_SPONSOR_NOT_ACTIVE, feedback_type_t::PEU_RESULT_UNAUTHORIZED},
        {PROVISION_RESULT_NOT_REACTIVATABLE,  feedback_type_t::PEU_RESULT_UNAUTHORIZED},
        {PROVISION_RESULT_PENDING_CREATED,    feedback_type_t::PEU_RESULT_PENDING},  /* old server */
        {PROVISION_RESULT_DUPLICATE_ACTIVE,   feedback_type_t::PEU_RESULT_DUPLICATE},
        {PROVISION_RESULT_DUPLICATE_INACTIVE, feedback_type_t::PEU_RESULT_DUPLICATE},
        {PROVISION_RESULT_DUPLICATE_PENDING,  feedback_type_t::PEU_RESULT_DUPLICATE},
        {PROVISION_RESULT_UNAUTHORIZED,       feedback_type_t::PEU_RESULT_UNAUTHORIZED},
        {PROVISION_RESULT_COMM_ERROR,         feedback_type_t::PEU_RESULT_ERROR},
        {0,                                   feedback_type_t::PEU_RESULT_ERROR},  /* reserved */
        {5,                                   feedback_type_t::PEU_RESULT_ERROR},  /* reserved */
        {99,                                  feedback_type_t::PEU_RESULT_ERROR},  /* unknown */
    };
    for (const auto &c : cases) {
        Rig r(false);
        r.start();
        to_capture_send(r);
        r.fix.inject(make_result(c.reason));
        TEST_ASSERT_EQUAL(PEU_STATE_RESULT, r.fsm.state());
        TEST_ASSERT_EQUAL(c.fb, r.feedback.last());
        TEST_ASSERT_EQUAL_INT64(r.clock.now_ms() + RESULT_MS, r.fix.deadline());
    }
}

/* PEU-08: a result that arrives outside CAPTURE_SEND (late, or unsolicited)
 * changes neither state nor feedback. */
void test_result_outside_capture_send_ignored(void) {
    Rig r(true);
    r.start();                                     /* IDLE */
    r.feedback.reset();
    r.fix.inject(make_result(PROVISION_RESULT_PENDING_CREATED));
    TEST_ASSERT_EQUAL(PEU_STATE_IDLE, r.fsm.state());

    r.fix.inject(make_arm());                      /* ARMED */
    r.feedback.reset();
    r.fix.inject(make_result(PROVISION_RESULT_UNAUTHORIZED));
    TEST_ASSERT_EQUAL(PEU_STATE_ARMED, r.fsm.state());
    TEST_ASSERT_TRUE(r.feedback.indications.empty());
}

/* PEU-09: IDLE sleeps at exactly IDLE_TIMEOUT_MS, not one millisecond early. */
void test_idle_to_sleep_at_exact_timeout(void) {
    Rig r(true);
    r.start();
    r.clock.advance(IDLE_MS - 1);
    r.fix.tick_timeout();
    TEST_ASSERT_EQUAL(PEU_STATE_IDLE, r.fsm.state());
    r.clock.advance(1);
    r.fix.tick_timeout();
    TEST_ASSERT_EQUAL(PEU_STATE_SLEEP, r.fsm.state());
    TEST_ASSERT_EQUAL_INT64(0, r.fix.deadline());
}

/* PEU-10: an ARMED timeout returns to IDLE with a button, and re-arms with a
 * fresh deadline without one. */
void test_armed_timeout(void) {
    Rig with(true);
    with.start();
    with.fix.inject(make_arm());
    with.clock.advance(ARM_MS - 1);
    with.fix.tick_timeout();
    TEST_ASSERT_EQUAL(PEU_STATE_ARMED, with.fsm.state());
    with.clock.advance(1);
    with.fix.tick_timeout();
    TEST_ASSERT_EQUAL(PEU_STATE_IDLE, with.fsm.state());

    Rig without(false);
    without.start();
    without.clock.advance(ARM_MS);
    without.fix.tick_timeout();
    TEST_ASSERT_EQUAL(PEU_STATE_ARMED, without.fsm.state());
    TEST_ASSERT_EQUAL_INT64(without.clock.now_ms() + ARM_MS, without.fix.deadline());
}

/* PEU-11: the result shows for RESULT_DISPLAY_MS, then returns to IDLE with
 * a button or ARMED without one. */
void test_result_returns_after_display_time(void) {
    for (const bool with_arm : {true, false}) {
        Rig r(with_arm);
        r.start();
        to_capture_send(r);
        r.fix.inject(make_result(PROVISION_RESULT_PENDING_CREATED));
        r.clock.advance(RESULT_MS - 1);
        r.fix.tick_timeout();
        TEST_ASSERT_EQUAL(PEU_STATE_RESULT, r.fsm.state());
        r.clock.advance(1);
        r.fix.tick_timeout();
        TEST_ASSERT_EQUAL(with_arm ? PEU_STATE_IDLE : PEU_STATE_ARMED, r.fsm.state());
    }
}

/* PEU-12 (F3): a capture the server never answers (request dropped while
 * WiFi is down, queue full, lost reply) times out after PROVISION_TIMEOUT_MS
 * and shows an error, instead of wedging in CAPTURE_SEND until reboot. */
void test_capture_send_times_out(void) {
    Rig r(true);
    r.start();
    to_capture_send(r);
    TEST_ASSERT_EQUAL_INT64(r.clock.now_ms() + PROV_MS, r.fix.deadline());

    r.clock.advance(PROV_MS - 1);
    r.fix.tick_timeout();
    TEST_ASSERT_EQUAL(PEU_STATE_CAPTURE_SEND, r.fsm.state());
    r.clock.advance(1);
    r.fix.tick_timeout();
    TEST_ASSERT_EQUAL(PEU_STATE_RESULT, r.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_RESULT_ERROR, r.feedback.last());

    /* Then the normal result path: back to IDLE, and a late reply is ignored. */
    r.clock.advance(RESULT_MS);
    r.fix.tick_timeout();
    TEST_ASSERT_EQUAL(PEU_STATE_IDLE, r.fsm.state());
    r.fix.inject(make_result(PROVISION_RESULT_PENDING_CREATED));
    TEST_ASSERT_EQUAL(PEU_STATE_IDLE, r.fsm.state());
}

/* PEU-14 (D-T5): a request that cannot be published (bus full) shows the
 * error at once instead of waiting out the capture timeout. */
void test_unpublished_capture_shows_error(void) {
    Rig r(false);
    r.start();
    to_await_confirm(r);
    event_bus_fake_fail_next(1, PORTUNUS_ERR_QUEUE_FULL);
    r.fix.inject(sponsor_card());
    TEST_ASSERT_EQUAL(PEU_STATE_RESULT, r.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_RESULT_ERROR, r.feedback.last());
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_count_of(EVENT_PROVISION_REQUEST));
}

/* PEU-15 (D-T5, option a): an event lost to the full FSM queue during a
 * capture shows the error at once (it was most likely the result); in any
 * other state it is only logged. */
void test_dropped_event_during_capture_shows_error(void) {
    Rig r(true);
    r.start();
    to_capture_send(r);
    for (int i = 0; i < 9; ++i) r.fix.bridge(make_arm());   /* 8 fit, 1 lost */
    TEST_ASSERT_EQUAL_UINT32(1, r.fix.dropped());
    TEST_ASSERT_EQUAL_UINT32(1, event_bus_lost_events());   /* reported for the heartbeat */
    r.fix.check_dropped();
    TEST_ASSERT_EQUAL(PEU_STATE_RESULT, r.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_RESULT_ERROR, r.feedback.last());

    Rig idle(true);
    idle.start();                                            /* IDLE */
    idle.feedback.reset();
    for (int i = 0; i < 9; ++i) idle.fix.bridge(make_card());
    TEST_ASSERT_EQUAL_UINT32(1, idle.fix.dropped());
    idle.fix.check_dropped();
    TEST_ASSERT_EQUAL(PEU_STATE_IDLE, idle.fsm.state());
    TEST_ASSERT_TRUE(idle.feedback.indications.empty());
}

/* PEU-13: an out-of-range new-card uid_len is clamped to the request's UID buffer. */
void test_oversize_uid_len_clamped(void) {
    Rig r(false);
    r.start();
    const uint8_t uid10[] = {1, 2, 3, 4, 5, 6, 7, 8, 9, 10};
    r.fix.inject(sponsor_card());
    r.fix.inject(make_card(uid10, 200));
    r.fix.inject(sponsor_card());
    const portunus_event_t *req = event_bus_fake_at(0);
    TEST_ASSERT_NOT_NULL(req);
    TEST_ASSERT_EQUAL_UINT8(sizeof req->payload.provision_request.credential_uid,
                            req->payload.provision_request.credential_uid_len);
    TEST_ASSERT_EQUAL_HEX8_ARRAY(uid10, req->payload.provision_request.credential_uid,
                                 sizeof uid10);
}

/* D-T9: start() subscribes and runs the tasks; stop() unsubscribes, ends both
 * tasks promptly and turns the LED off; the FSM starts again afterwards. */
void test_start_stop_restart(void) {
    FakeCredentialReader reader;
    FakeFeedback         feedback;
    FakeArm              arm;
    FakeClock            clock;
    ProvisioningFSM      fsm(&reader, &feedback, &arm, &clock);

    TEST_ASSERT_EQUAL(PORTUNUS_OK, fsm.init());
    TEST_ASSERT_EQUAL(PORTUNUS_OK, fsm.start());
    TEST_ASSERT_EQUAL_size_t(std::size(ProvisioningFSM::kSubscribedEvents), event_bus_fake_subscriber_count());
    TEST_ASSERT_EQUAL(PEU_STATE_IDLE, fsm.state());
    TEST_ASSERT_EQUAL(PORTUNUS_ERR_ALREADY_INIT, fsm.start());
    vTaskDelay(pdMS_TO_TICKS(100));

    const TickType_t t0 = xTaskGetTickCount();
    TEST_ASSERT_EQUAL(PORTUNUS_OK, fsm.stop());
    TEST_ASSERT_LESS_THAN_UINT32(500, (xTaskGetTickCount() - t0) * portTICK_PERIOD_MS);
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_subscriber_count());
    TEST_ASSERT_EQUAL(feedback_type_t::NONE, feedback.last());
    TEST_ASSERT_EQUAL(PORTUNUS_OK, fsm.stop());

    TEST_ASSERT_EQUAL(PORTUNUS_OK, fsm.start());
    TEST_ASSERT_EQUAL_size_t(std::size(ProvisioningFSM::kSubscribedEvents), event_bus_fake_subscriber_count());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_IDLE, feedback.last());
    TEST_ASSERT_EQUAL(PORTUNUS_OK, fsm.stop());
}

/* Sponsor scanned and the list answered: now in SELECT_DOORS. */
static void to_select_doors(PickerRig &r, uint8_t count = 3) {
    if (r.fsm.state() != PEU_STATE_ARMED) r.fix.inject(make_arm());
    r.fix.inject(sponsor_card());
    TEST_ASSERT_EQUAL(PEU_STATE_LOAD_DOORS, r.fsm.state());
    answer_doors(r, count);
    TEST_ASSERT_EQUAL(PEU_STATE_SELECT_DOORS, r.fsm.state());
}

/* ── Door picker tests (audit Q12) ────────────────────────────────────────── */

/* PEU-30: the sponsor's scan asks for their doors; they tick rows 0 and 2
 * and press Next; the new card and the confirm scan then send one request
 * carrying exactly those rows and the list's digest. */
void test_picker_flow_sends_the_pick(void) {
    PickerRig r;
    r.start();
    TEST_ASSERT_TRUE(r.display.on);
    r.fix.inject(sponsor_card());
    TEST_ASSERT_EQUAL(PEU_STATE_LOAD_DOORS, r.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::CARD_READ, r.feedback.last());
    TEST_ASSERT_EQUAL_INT64(r.clock.now_ms() + PROV_MS, r.fix.deadline());
    const event_sponsor_doors_request_t q = last_doors_request();
    TEST_ASSERT_EQUAL_UINT8(sizeof SPONSOR, q.sponsor_uid_len);
    TEST_ASSERT_EQUAL_HEX8_ARRAY(SPONSOR, q.sponsor_uid, sizeof SPONSOR);
    TEST_ASSERT_NOT_EQUAL(0, q.seq);

    answer_doors(r, 3);
    TEST_ASSERT_EQUAL(PEU_STATE_SELECT_DOORS, r.fsm.state());
    TEST_ASSERT_EQUAL_INT64(r.clock.now_ms() + PICK_MS, r.fix.deadline());
    r.fix.inject(tap_button(picker_button_t::NEXT));         /* nothing ticked yet */
    TEST_ASSERT_EQUAL(PEU_STATE_SELECT_DOORS, r.fsm.state());
    r.fix.inject(tap_row(0));
    r.fix.inject(tap_row(2));
    r.fix.inject(tap_button(picker_button_t::NEXT));
    TEST_ASSERT_EQUAL(PEU_STATE_AWAIT_NEW_CARD, r.fsm.state());

    r.fix.inject(make_card());
    r.fix.inject(sponsor_card());
    TEST_ASSERT_EQUAL(PEU_STATE_CAPTURE_SEND, r.fsm.state());
    const portunus_event_t *req = find_event(EVENT_PROVISION_REQUEST);
    TEST_ASSERT_NOT_NULL(req);
    TEST_ASSERT_TRUE(req->payload.provision_request.has_pick);
    TEST_ASSERT_EQUAL_HEX32(0x5, req->payload.provision_request.door_mask);
    TEST_ASSERT_EQUAL_HEX8_ARRAY(DIGEST, req->payload.provision_request.doors_digest, sizeof DIGEST);
    TEST_ASSERT_EQUAL_HEX8_ARRAY(UID7, req->payload.provision_request.credential_uid, sizeof UID7);
}

/* Sponsor, new card, confirm on a PEU with no picker step: the request
 * must carry no pick. */
static void assert_copy_all_flow(ProvisioningFSM &fsm, ProvisioningFSMTestFixture &fix) {
    fix.inject(sponsor_card());
    TEST_ASSERT_EQUAL(PEU_STATE_AWAIT_NEW_CARD, fsm.state());
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_count_of(EVENT_SPONSOR_DOORS_REQUEST));
    fix.inject(make_card());
    fix.inject(sponsor_card());
    const portunus_event_t *req = find_event(EVENT_PROVISION_REQUEST);
    TEST_ASSERT_NOT_NULL(req);
    TEST_ASSERT_FALSE(req->payload.provision_request.has_pick);
    TEST_ASSERT_EQUAL_HEX32(0, req->payload.provision_request.door_mask);
}

/* PEU-31: the picker needs a working screen and touch panel. Without
 * either the sponsor goes straight to the new card and every door is
 * copied, as before; a screen without touch still shows each step. */
void test_no_picker_without_screen_and_touch(void) {
    {
        PickerRig r;
        r.display.init_result = PORTUNUS_ERR_SPI_INIT;
        r.start();
        TEST_ASSERT_FALSE(r.display.on);
        assert_copy_all_flow(r.fsm, r.fix);
    }
    setUp();
    {
        PickerRig r;
        r.touch.init_result = PORTUNUS_ERR_SPI_INIT;
        r.start();
        TEST_ASSERT_TRUE(r.display.on);
        assert_copy_all_flow(r.fsm, r.fix);
    }
    setUp();
    {
        FakeCredentialReader       reader;
        FakeDisplay                display;
        FakeClock                  clock;
        ProvisioningFSM            fsm(&reader, nullptr, nullptr, &clock, &display, nullptr);
        ProvisioningFSMTestFixture fix(fsm);
        TEST_ASSERT_EQUAL(PORTUNUS_OK, fsm.init());
        fix.enter_initial_state();
        TEST_ASSERT_TRUE(display.on);
        const int before = display.draws;
        assert_copy_all_flow(fsm, fix);
        TEST_ASSERT_GREATER_THAN_INT(before, display.draws);
    }
}

/* PEU-32: a refused or failed door list ends the flow with its result and
 * sends nothing; a sponsor with no doors to hand on is refused. */
void test_door_list_refusals(void) {
    struct Case { sponsor_doors_result_reason_t reason; feedback_type_t fb; };
    const Case cases[] = {
        {SPONSOR_DOORS_RESULT_SPONSOR_NOT_ACTIVE, feedback_type_t::PEU_RESULT_UNAUTHORIZED},
        {SPONSOR_DOORS_RESULT_UNAUTHORIZED,       feedback_type_t::PEU_RESULT_UNAUTHORIZED},
        {SPONSOR_DOORS_RESULT_COMM_ERROR,         feedback_type_t::PEU_RESULT_ERROR},
    };
    for (const Case &c : cases) {
        PickerRig r;
        r.start();
        r.fix.inject(sponsor_card());
        r.fix.inject(doors_result(last_doors_request().seq, c.reason, 0));
        TEST_ASSERT_EQUAL(PEU_STATE_RESULT, r.fsm.state());
        TEST_ASSERT_EQUAL(c.fb, r.feedback.last());
    }

    PickerRig empty;
    empty.start();
    empty.fix.inject(sponsor_card());
    answer_doors(empty, 0);
    TEST_ASSERT_EQUAL(PEU_STATE_RESULT, empty.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_RESULT_UNAUTHORIZED, empty.feedback.last());

    /* An OK whose list is not in the slot is an error, not an empty picker. */
    door_list_clear();
    PickerRig lost;
    lost.start();
    lost.fix.inject(sponsor_card());
    lost.fix.inject(doors_result(last_doors_request().seq, SPONSOR_DOORS_RESULT_OK, 3));
    TEST_ASSERT_EQUAL(PEU_STATE_RESULT, lost.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_RESULT_ERROR, lost.feedback.last());
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_count_of(EVENT_PROVISION_REQUEST));
}

/* PEU-33: an answer to an abandoned request is ignored: after a cancel the
 * next sponsor's flow asks again under a new seq, and only that answer
 * opens the picker. */
void test_stale_door_list_ignored(void) {
    PickerRig r(true);
    r.start();
    r.fix.inject(make_arm());
    r.fix.inject(sponsor_card());
    const uint32_t first = last_doors_request().seq;
    r.fix.inject(make_arm());                                 /* cancel */
    TEST_ASSERT_EQUAL(PEU_STATE_IDLE, r.fsm.state());
    r.fix.inject(make_arm());
    r.fix.inject(sponsor_card());
    const uint32_t second = last_doors_request().seq;
    TEST_ASSERT_NOT_EQUAL(first, second);

    r.fix.inject(doors_result(first, SPONSOR_DOORS_RESULT_OK, 3));
    TEST_ASSERT_EQUAL(PEU_STATE_LOAD_DOORS, r.fsm.state());
    answer_doors(r, 3);
    TEST_ASSERT_EQUAL(PEU_STATE_SELECT_DOORS, r.fsm.state());

    /* A result or a tap outside its state does nothing. */
    r.fix.inject(doors_result(second, SPONSOR_DOORS_RESULT_COMM_ERROR, 0));
    TEST_ASSERT_EQUAL(PEU_STATE_SELECT_DOORS, r.fsm.state());
    PickerRig idle(true);
    idle.start();
    idle.fix.inject(tap_button(picker_button_t::CANCEL));
    TEST_ASSERT_EQUAL(PEU_STATE_IDLE, idle.fsm.state());
}

/* PEU-34: Cancel, the arm button and the timeout all abandon the picker
 * and send nothing; each tap gives the sponsor the full time again. */
void test_picker_cancel_and_timeout(void) {
    {
        PickerRig r;
        r.start();
        to_select_doors(r);
        r.fix.inject(tap_row(1));
        r.fix.inject(tap_button(picker_button_t::CANCEL));
        TEST_ASSERT_EQUAL(PEU_STATE_RESULT, r.fsm.state());
        TEST_ASSERT_EQUAL(feedback_type_t::PEU_RESULT_CANCELLED, r.feedback.last());
    }
    {
        PickerRig r(true);
        r.start();
        to_select_doors(r);
        r.fix.inject(make_arm());
        TEST_ASSERT_EQUAL(PEU_STATE_IDLE, r.fsm.state());
    }
    {
        PickerRig r;
        r.start();
        to_select_doors(r);
        r.clock.advance(PICK_MS - 1);
        r.fix.inject(tap_row(0));                             /* still choosing */
        TEST_ASSERT_EQUAL_INT64(r.clock.now_ms() + PICK_MS, r.fix.deadline());
        r.clock.advance(PICK_MS - 1);
        r.fix.tick_timeout();
        TEST_ASSERT_EQUAL(PEU_STATE_SELECT_DOORS, r.fsm.state());
        r.clock.advance(1);
        r.fix.tick_timeout();
        TEST_ASSERT_EQUAL(PEU_STATE_ARMED, r.fsm.state());    /* no arm button: back to ARMED */
    }
    {
        PickerRig r;
        r.start();
        r.fix.inject(sponsor_card());
        r.clock.advance(PROV_MS);
        r.fix.tick_timeout();
        TEST_ASSERT_EQUAL(PEU_STATE_RESULT, r.fsm.state());
        TEST_ASSERT_EQUAL(feedback_type_t::PEU_RESULT_ERROR, r.feedback.last());
    }
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_count_of(EVENT_PROVISION_REQUEST));
}

/* PEU-35: a pick does not outlive its flow: after a cancel at the new-card
 * step, the next flow sends only its own rows. */
void test_pick_forgotten_after_cancel(void) {
    PickerRig r(true);
    r.start();
    to_select_doors(r);
    r.fix.inject(tap_row(0));
    r.fix.inject(tap_button(picker_button_t::NEXT));
    TEST_ASSERT_EQUAL(PEU_STATE_AWAIT_NEW_CARD, r.fsm.state());
    r.fix.inject(make_arm());                                 /* cancel */
    TEST_ASSERT_EQUAL(PEU_STATE_IDLE, r.fsm.state());

    to_select_doors(r, 2);
    r.fix.inject(tap_row(1));
    r.fix.inject(tap_button(picker_button_t::NEXT));
    r.fix.inject(make_card());
    r.fix.inject(sponsor_card());
    const portunus_event_t *req = find_event(EVENT_PROVISION_REQUEST);
    TEST_ASSERT_NOT_NULL(req);
    TEST_ASSERT_EQUAL_HEX32(0x2, req->payload.provision_request.door_mask);
}

/* PEU-36: DOORS_CHANGED (the sponsor's doors changed after the picker
 * showed them) ends in an error result. */
void test_doors_changed_result(void) {
    PickerRig r;
    r.start();
    to_select_doors(r);
    r.fix.inject(tap_row(0));
    r.fix.inject(tap_button(picker_button_t::NEXT));
    r.fix.inject(make_card());
    r.fix.inject(sponsor_card());
    r.fix.inject(make_result(PROVISION_RESULT_DOORS_CHANGED));
    TEST_ASSERT_EQUAL(PEU_STATE_RESULT, r.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_RESULT_ERROR, r.feedback.last());
}

/* PEU-38: a PEU the server does not know ends in the refused pattern, not
 * the comm error (GRPC-OPS-01). */
void test_not_commissioned_result(void) {
    Rig r(false);
    r.start();
    to_capture_send(r);
    r.fix.inject(make_result(PROVISION_RESULT_NOT_COMMISSIONED));
    TEST_ASSERT_EQUAL(PEU_STATE_RESULT, r.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_RESULT_UNAUTHORIZED, r.feedback.last());
}

/* PEU-37: a lost event while waiting for the door list shows the error at
 * once; Sleep turns the screen off and the arm button turns it back on. */
void test_picker_drop_and_sleep(void) {
    PickerRig r(true);
    r.start();
    r.fix.inject(make_arm());
    r.fix.inject(sponsor_card());
    TEST_ASSERT_EQUAL(PEU_STATE_LOAD_DOORS, r.fsm.state());
    for (int i = 0; i < 9; ++i) r.fix.bridge(make_card());   /* the ninth is dropped */
    TEST_ASSERT_GREATER_THAN_UINT32(0, r.fix.dropped());
    r.fix.check_dropped();
    TEST_ASSERT_EQUAL(PEU_STATE_RESULT, r.fsm.state());
    TEST_ASSERT_EQUAL(feedback_type_t::PEU_RESULT_ERROR, r.feedback.last());
    while (r.fix.drain_one()) {}

    r.clock.advance(RESULT_MS);
    r.fix.tick_timeout();
    TEST_ASSERT_EQUAL(PEU_STATE_IDLE, r.fsm.state());
    r.clock.advance(IDLE_MS);
    r.fix.tick_timeout();
    TEST_ASSERT_EQUAL(PEU_STATE_SLEEP, r.fsm.state());
    TEST_ASSERT_FALSE(r.display.on);
    r.fix.inject(make_arm());
    TEST_ASSERT_TRUE(r.display.on);
}

extern "C" void app_main(void) {
    UNITY_BEGIN();
    RUN_TEST(test_init_requires_working_reader);
    RUN_TEST(test_initial_state_depends_on_arm);
    RUN_TEST(test_arm_button_cycle);
    RUN_TEST(test_arm_ignored_in_capture_send_and_result);
    RUN_TEST(test_sponsor_flow_publishes_one_request);
    RUN_TEST(test_same_card_and_wrong_confirm);
    RUN_TEST(test_arm_cancels_every_waiting_step);
    RUN_TEST(test_waiting_steps_time_out);
    RUN_TEST(test_card_outside_armed_publishes_nothing);
    RUN_TEST(test_result_reason_mapping);
    RUN_TEST(test_result_outside_capture_send_ignored);
    RUN_TEST(test_idle_to_sleep_at_exact_timeout);
    RUN_TEST(test_armed_timeout);
    RUN_TEST(test_result_returns_after_display_time);
    RUN_TEST(test_capture_send_times_out);
    RUN_TEST(test_oversize_uid_len_clamped);
    RUN_TEST(test_unpublished_capture_shows_error);
    RUN_TEST(test_dropped_event_during_capture_shows_error);
    RUN_TEST(test_start_stop_restart);
    RUN_TEST(test_picker_flow_sends_the_pick);
    RUN_TEST(test_no_picker_without_screen_and_touch);
    RUN_TEST(test_door_list_refusals);
    RUN_TEST(test_stale_door_list_ignored);
    RUN_TEST(test_picker_cancel_and_timeout);
    RUN_TEST(test_pick_forgotten_after_cancel);
    RUN_TEST(test_doors_changed_result);
    RUN_TEST(test_picker_drop_and_sleep);
    RUN_TEST(test_not_commissioned_result);
    int failures = UNITY_END();
    exit(failures);
}
