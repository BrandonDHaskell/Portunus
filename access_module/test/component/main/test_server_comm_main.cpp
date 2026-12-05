/* Component tier, server_comm variants: ESP-IDF linux target.
 *
 * Built with -DPORTUNUS_TEST_SERVER_COMM=ON. The real server_comm runs its
 * own task against fakes: grpc_client (scripted per RPC method), wifi_mgr
 * (connectivity knob), net_info, and the fake event bus. Tests publish
 * events, then wait (bounded) for what server_comm publishes back.
 *
 *   sc         access point, HMAC on      SC-01..05, 07..11, 13, 14, 18, PROTO-19
 *   sc-nohmac  access point, HMAC off     SC-12
 *   sc-peu     provisioning console       SC-03, SC-06 and the provision path
 */

#include "unity.h"
#include "server_comm.hpp"
#include "access_protocol.hpp"
#include "security_config.hpp"
#include "event_bus.hpp"
#include "error_codes.hpp"
#include "event_types.hpp"
#include "credential_types.h"
#include "door_list.hpp"
#include "sdkconfig.h"

#include "grpc_client_fake.hpp"
#include "wifi_mgr_fake.hpp"
#include "../components/event_bus/include/event_bus_fake.hpp"

#include "portunus/v1/portunus.pb.h"
#include <pb_decode.h>
#include <pb_encode.h>
#include "mbedtls/md.h"

#include "freertos/FreeRTOS.h"
#include "freertos/task.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <atomic>
#include <string>
#include <vector>

static const char *HEARTBEAT_RPC = "/portunus.v1.PortunusService/SendHeartbeat";
static const char *ACCESS_RPC    = "/portunus.v1.PortunusService/RequestAccess";
static const char *PROVISION_RPC = "/portunus.v1.PortunusService/ProvisionCredential";
#ifdef CONFIG_PORTUNUS_MODULE_TYPE_PROVISIONING_CONSOLE
static const char *DOORS_RPC     = "/portunus.v1.PortunusService/ListSponsorDoors";
#endif

/* The shared vector file's key, so PROTO-19 can compare signatures with it. */
static const char *SECRET = "portunus-test-vector-key-not-a-secret";
static const char *MODULE = "door-001";

/* ── Clock-setter fake ────────────────────────────────────────────────────── */

static int            g_set_time_calls  = 0;
static struct timeval g_set_time_last   = {};
static int fake_set_time(const struct timeval *tv) {
    ++g_set_time_calls;
    g_set_time_last = *tv;
    return 0;
}

void setUp(void) {
    event_bus_fake_reset();
    event_bus_init();
    grpc_fake_reset();
    wifi_mgr_fake_set_connected(true);
    g_set_time_calls = 0;
    g_set_time_last  = {};
    server_comm_set_clock_setter_for_test(fake_set_time);
}

void tearDown(void) {
    server_comm_reset_for_test();
}

/* ── Helpers ──────────────────────────────────────────────────────────────── */

static portunus_err_t start(const char *secret = SECRET) {
    portunus_device_config_t cfg = {};
    snprintf(cfg.module_id, sizeof cfg.module_id, "%s", MODULE);
    snprintf(cfg.server_host, sizeof cfg.server_host, "%s", "10.0.0.2");
    cfg.grpc_port = 50051;
    snprintf(cfg.hmac_secret, sizeof cfg.hmac_secret, "%s", secret);
    return server_comm_init(&cfg);
}

/* Poll until pred() holds or timeout_ms passes. */
template <typename Pred>
static bool wait_for(Pred pred, int timeout_ms = 2000) {
    for (int t = 0; t < timeout_ms; t += 10) {
        if (pred()) return true;
        vTaskDelay(pdMS_TO_TICKS(10));
    }
    return pred();
}

static void settle(int ms = 300) { vTaskDelay(pdMS_TO_TICKS(ms)); }

static std::string hmac_hex(const std::string &data, const char *key = SECRET) {
    unsigned char raw[32];
    mbedtls_md_hmac(mbedtls_md_info_from_type(MBEDTLS_MD_SHA256),
                    reinterpret_cast<const unsigned char *>(key), strlen(key),
                    reinterpret_cast<const unsigned char *>(data.data()), data.size(), raw);
    char hex[65];
    for (int i = 0; i < 32; ++i) snprintf(&hex[2 * i], 3, "%02x", raw[i]);
    return hex;
}

template <typename Msg>
static std::vector<uint8_t> encode(const pb_msgdesc_t *fields, const Msg &msg) {
    std::vector<uint8_t> buf(2048);   /* a full door list is about 1.2 KB */
    pb_ostream_t os = pb_ostream_from_buffer(buf.data(), buf.size());
    TEST_ASSERT_TRUE(pb_encode(&os, fields, &msg));
    buf.resize(os.bytes_written);
    return buf;
}

static grpc_fake_reply heartbeat_reply(const char *server_time,
                                       const std::vector<uint8_t> &challenge = {}) {
    portunus_v1_HeartbeatResponse r = portunus_v1_HeartbeatResponse_init_zero;
    r.ok = true;
    r.known = true;
    snprintf(r.server_time, sizeof r.server_time, "%s", server_time);
    r.challenge.size = static_cast<pb_size_t>(challenge.size());
    memcpy(r.challenge.bytes, challenge.data(), challenge.size());
    grpc_fake_reply reply;
    reply.body = encode(portunus_v1_HeartbeatResponse_fields, r);
    return reply;
}

static portunus_v1_HeartbeatRequest decode_heartbeat(const grpc_fake_call &call) {
    portunus_v1_HeartbeatRequest req = portunus_v1_HeartbeatRequest_init_zero;
    pb_istream_t is = pb_istream_from_buffer(call.request.data(), call.request.size());
    TEST_ASSERT_TRUE(pb_decode(&is, portunus_v1_HeartbeatRequest_fields, &req));
    return req;
}

static portunus_v1_AccessRequest decode_access(const grpc_fake_call &call) {
    portunus_v1_AccessRequest req = portunus_v1_AccessRequest_init_zero;
    pb_istream_t is = pb_istream_from_buffer(call.request.data(), call.request.size());
    TEST_ASSERT_TRUE(pb_decode(&is, portunus_v1_AccessRequest_fields, &req));
    return req;
}

enum class Sig { VALID, MISSING, WRONG };

/* Answers a RequestAccess the way the server would, signing over the
 * request's own nonce. */
static grpc_fake_responder access_responder(bool granted, const char *reason, Sig sig) {
    return [granted, reason, sig](const grpc_fake_call &call) {
        portunus_v1_AccessRequest req = portunus_v1_AccessRequest_init_zero;
        pb_istream_t is = pb_istream_from_buffer(call.request.data(), call.request.size());
        pb_decode(&is, portunus_v1_AccessRequest_fields, &req);
        portunus_v1_AccessResponse r = portunus_v1_AccessResponse_init_zero;
        r.ok = true;
        r.known = true;
        r.granted = granted;
        snprintf(r.reason, sizeof r.reason, "%s", reason);
        snprintf(r.module_id, sizeof r.module_id, "%s", req.module_id);
        grpc_fake_reply reply;
        std::vector<uint8_t> body(256);
        pb_ostream_t os = pb_ostream_from_buffer(body.data(), body.size());
        pb_encode(&os, portunus_v1_AccessResponse_fields, &r);
        body.resize(os.bytes_written);
        reply.body = body;
        char nonce_hex[33];
        proto_hex_lower(req.nonce.bytes, req.nonce.size, nonce_hex, sizeof nonce_hex);
        char proj[PROTO_RESPONSE_PROJECTION_CAP];
        access_response_projection(proj, sizeof proj, req.module_id, req.card_uid,
                                   nonce_hex, sig == Sig::WRONG ? !granted : granted);
        if (sig != Sig::MISSING) reply.sig = hmac_hex(proj);
        return reply;
    };
}

static const credential_t CARD = {{0x04, 0xA3, 0x2B, 0x1C}, 4};

static std::string card_log_id(void) {
    char id[CREDENTIAL_LOG_ID_LEN];
    credential_uid_to_log_id(&CARD, id, sizeof id);
    return id;
}

static void publish_heartbeat(uint32_t seq) {
    portunus_event_t e;
    memset(&e, 0, sizeof e);
    e.id = EVENT_HEARTBEAT;
    e.payload.heartbeat.sequence = seq;
    event_bus_publish(&e);
}

/* The single access decision server_comm publishes for a card read. */
static portunus_event_t wait_decision(void) {
    TEST_ASSERT_TRUE_MESSAGE(wait_for([] {
        return event_bus_fake_count_of(EVENT_ACCESS_GRANTED) +
               event_bus_fake_count_of(EVENT_ACCESS_DENIED) >= 1;
    }), "no access decision published");
    settle(100);
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_count_of(EVENT_ACCESS_GRANTED) +
                                event_bus_fake_count_of(EVENT_ACCESS_DENIED));
    portunus_event_t e;
    for (size_t i = 0; event_bus_fake_copy(i, &e); ++i) {
        if (e.id == EVENT_ACCESS_GRANTED || e.id == EVENT_ACCESS_DENIED) return e;
    }
    TEST_FAIL();
    return e;
}

static std::vector<grpc_fake_call> calls_to(const char *method) {
    std::vector<grpc_fake_call> out;
    grpc_fake_call c;
    for (size_t i = 0; grpc_fake_get_call(i, &c); ++i) {
        if (c.method == method) out.push_back(c);
    }
    return out;
}

/* ── Every variant ────────────────────────────────────────────────────────── */

/* SC-02 */
void test_second_init_refused(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    TEST_ASSERT_EQUAL(PORTUNUS_ERR_ALREADY_INIT, start());
}

/* SC-03: exactly the subscriptions SERVER_COMM_SUBSCRIPTION_COUNT promises. */
void test_subscriptions(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    TEST_ASSERT_EQUAL_size_t(SERVER_COMM_SUBSCRIPTION_COUNT, event_bus_fake_subscriber_count());
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_subscribers_for(EVENT_HEARTBEAT));
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_subscribers_for(EVENT_CREDENTIAL_READ_ERROR));
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_subscribers_for(EVENT_CREDENTIAL_READER_RECOVERED));
#ifdef CONFIG_PORTUNUS_MODULE_TYPE_ACCESS_POINT
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_subscribers_for(EVENT_CREDENTIAL_READ));
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_subscribers_for(EVENT_PROVISION_REQUEST));
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_subscribers_for(EVENT_STRIKE_FAULT));
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_subscribers_for(EVENT_STRIKE_RECOVERED));
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_subscribers_for(EVENT_DOOR_OPENED));
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_subscribers_for(EVENT_DOOR_CLOSED));
#else
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_subscribers_for(EVENT_PROVISION_REQUEST));
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_subscribers_for(EVENT_SPONSOR_DOORS_REQUEST));
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_subscribers_for(EVENT_CREDENTIAL_READ));
#endif
}

/* SC-05: offline, a heartbeat makes no RPC and publishes nothing. */
void test_offline_heartbeat_is_dropped(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    wifi_mgr_fake_set_connected(false);
    publish_heartbeat(1);
    settle();
    TEST_ASSERT_EQUAL_size_t(0, grpc_fake_call_count());
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_count());   /* the heartbeat itself */
}

/* SC-13: a heartbeat with server_time sets the clock (plus RTT/2) and marks
 * it synced; a failed or unparseable one does not. */
void test_heartbeat_syncs_clock(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    publish_heartbeat(1);                                  /* nothing scripted: fails */
    TEST_ASSERT_TRUE(wait_for([] { return grpc_fake_call_count() >= 1; }));
    settle(100);
    TEST_ASSERT_FALSE(server_comm_clock_synced());
    TEST_ASSERT_EQUAL_INT(0, g_set_time_calls);

    grpc_fake_push_reply(HEARTBEAT_RPC, heartbeat_reply("not-a-time"));
    publish_heartbeat(2);
    TEST_ASSERT_TRUE(wait_for([] { return grpc_fake_call_count() >= 2; }));
    settle(100);
    TEST_ASSERT_FALSE(server_comm_clock_synced());

    grpc_fake_push_reply(HEARTBEAT_RPC, heartbeat_reply("2026-01-02T03:04:05.250Z"));
    publish_heartbeat(3);
    TEST_ASSERT_TRUE(wait_for([] { return server_comm_clock_synced(); }));
    TEST_ASSERT_EQUAL_INT(1, g_set_time_calls);
    struct timeval want;
    TEST_ASSERT_TRUE(proto_parse_server_time("2026-01-02T03:04:05.250Z", &want));
    TEST_ASSERT_EQUAL_INT64(want.tv_sec, g_set_time_last.tv_sec);
    TEST_ASSERT_GREATER_OR_EQUAL_INT64(want.tv_usec, g_set_time_last.tv_usec);  /* + RTT/2 */
    TEST_ASSERT_LESS_THAN_INT64(want.tv_usec + 500000, g_set_time_last.tv_usec);
}

static void publish_id(portunus_event_id_t id) {
    portunus_event_t e;
    memset(&e, 0, sizeof e);
    e.id = id;
    event_bus_publish(&e);
}

/* Publish heartbeat `seq` and decode the HeartbeatRequest it sends. */
static portunus_v1_HeartbeatRequest sent_heartbeat(uint32_t seq) {
    const size_t before = calls_to(HEARTBEAT_RPC).size();
    publish_heartbeat(seq);
    TEST_ASSERT_TRUE(wait_for([before] { return calls_to(HEARTBEAT_RPC).size() > before; }));
    const grpc_fake_call call = calls_to(HEARTBEAT_RPC).back();
    portunus_v1_HeartbeatRequest req = portunus_v1_HeartbeatRequest_init_zero;
    pb_istream_t is = pb_istream_from_buffer(call.request.data(), call.request.size());
    TEST_ASSERT_TRUE(pb_decode(&is, portunus_v1_HeartbeatRequest_fields, &req));
    TEST_ASSERT_EQUAL_UINT32(seq, req.sequence);
    return req;
}

/* SC-19: the heartbeat carries module health. dropped_events is the bus's
 * lost-event total in every variant. Access points report reader and strike
 * health (healthy until told otherwise) and the door once it is known; other
 * modules omit all three. */
void test_heartbeat_reports_health(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());

    portunus_v1_HeartbeatRequest hb = sent_heartbeat(1);
    TEST_ASSERT_EQUAL_UINT32(0, hb.dropped_events);
#ifdef CONFIG_PORTUNUS_MODULE_TYPE_ACCESS_POINT
    TEST_ASSERT_TRUE(hb.has_reader_ok);
    TEST_ASSERT_TRUE(hb.reader_ok);
    TEST_ASSERT_TRUE(hb.has_strike_ok);
    TEST_ASSERT_TRUE(hb.strike_ok);
    TEST_ASSERT_FALSE(hb.has_door_closed);       /* no door event yet */

    publish_id(EVENT_CREDENTIAL_READ_ERROR);
    publish_id(EVENT_STRIKE_FAULT);
    publish_id(EVENT_DOOR_OPENED);
    event_bus_note_subscriber_drop();
    event_bus_note_subscriber_drop();
    hb = sent_heartbeat(2);
    TEST_ASSERT_FALSE(hb.reader_ok);
    TEST_ASSERT_FALSE(hb.strike_ok);
    TEST_ASSERT_TRUE(hb.has_door_closed);
    TEST_ASSERT_FALSE(hb.door_closed);
    TEST_ASSERT_EQUAL_UINT32(2, hb.dropped_events);

    publish_id(EVENT_CREDENTIAL_READER_RECOVERED);
    publish_id(EVENT_STRIKE_RECOVERED);
    publish_id(EVENT_DOOR_CLOSED);
    hb = sent_heartbeat(3);
    TEST_ASSERT_TRUE(hb.reader_ok);
    TEST_ASSERT_TRUE(hb.strike_ok);
    TEST_ASSERT_TRUE(hb.door_closed);
#else
    TEST_ASSERT_FALSE(hb.has_reader_ok);
    TEST_ASSERT_FALSE(hb.has_strike_ok);
    TEST_ASSERT_FALSE(hb.has_door_closed);
    event_bus_note_subscriber_drop();
    hb = sent_heartbeat(2);
    TEST_ASSERT_FALSE(hb.has_reader_ok);
    TEST_ASSERT_EQUAL_UINT32(1, hb.dropped_events);
#endif
}

/* SC-16: keepalive. The idle tick is shortened to 20 ms; the PING still
 * needs 30 empty ticks (about 600 ms here, 30 s in production). Timing
 * bounds are loose (none before 20 ticks, one by 60), so an off-by-one in
 * the threshold is not caught here. */
static constexpr int KEEPALIVE_TICK_MS = 20;

/* SC-16a: connected and idle, a PING goes out after the idle ticks, then
 * again every interval. */
void test_keepalive_ping_when_idle(void) {
    server_comm_set_idle_tick_ms_for_test(KEEPALIVE_TICK_MS);
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    settle(20 * KEEPALIVE_TICK_MS);
    TEST_ASSERT_EQUAL_INT(0, grpc_fake_ping_count());           /* not yet */
    TEST_ASSERT_TRUE(wait_for([] { return grpc_fake_ping_count() >= 1; }, 40 * KEEPALIVE_TICK_MS));
    settle(15 * KEEPALIVE_TICK_MS);
    TEST_ASSERT_EQUAL_INT(1, grpc_fake_ping_count());           /* one per interval */
    TEST_ASSERT_TRUE(wait_for([] { return grpc_fake_ping_count() >= 2; }, 40 * KEEPALIVE_TICK_MS));
    TEST_ASSERT_EQUAL_size_t(0, grpc_fake_call_count());        /* PINGs, not RPCs */
}

/* SC-16b: with the gRPC connection down there is nothing to keep alive. */
void test_no_keepalive_when_disconnected(void) {
    server_comm_set_idle_tick_ms_for_test(KEEPALIVE_TICK_MS);
    grpc_fake_set_connected(false);
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    settle(80 * KEEPALIVE_TICK_MS);                              /* well over two intervals */
    TEST_ASSERT_EQUAL_INT(0, grpc_fake_ping_count());
}

/* SC-16c: traffic restarts the idle count, so a busy link sends no PING. */
void test_keepalive_counts_from_last_activity(void) {
    server_comm_set_idle_tick_ms_for_test(KEEPALIVE_TICK_MS);
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    settle(20 * KEEPALIVE_TICK_MS);
    publish_heartbeat(1);                                        /* activity at ~tick 20 */
    settle(20 * KEEPALIVE_TICK_MS);                              /* ~tick 40 from start */
    TEST_ASSERT_EQUAL_INT(0, grpc_fake_ping_count());
    TEST_ASSERT_TRUE(wait_for([] { return grpc_fake_ping_count() >= 1; }, 40 * KEEPALIVE_TICK_MS));
}

/* SC-16d: a failed PING is logged and the keepalive carries on. */
void test_failed_keepalive_is_retried_next_interval(void) {
    server_comm_set_idle_tick_ms_for_test(KEEPALIVE_TICK_MS);
    grpc_fake_set_ping_result(PORTUNUS_ERR_HTTP_CONNECT);
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    TEST_ASSERT_TRUE(wait_for([] { return grpc_fake_ping_count() >= 2; }, 100 * KEEPALIVE_TICK_MS));
}

/* SC-18: RPC paths are /{package}.{service}/{rpc} from portunus.proto. */
static std::string rpc_path(const char *rpc) {
    FILE *f = fopen(PORTUNUS_PROTO_FILE, "r");
    TEST_ASSERT_NOT_NULL_MESSAGE(f, PORTUNUS_PROTO_FILE);
    char line[256], package[64] = "", service[64] = "", name[64];
    bool has_rpc = false;
    while (fgets(line, sizeof line, f) != nullptr) {
        sscanf(line, " package %63[^;];", package);
        sscanf(line, " service %63s", service);
        if (sscanf(line, " rpc %63[^( ]", name) == 1 && strcmp(name, rpc) == 0) has_rpc = true;
    }
    fclose(f);
    TEST_ASSERT_TRUE_MESSAGE(has_rpc, rpc);
    return std::string("/") + package + "." + service + "/" + rpc;
}

void test_rpc_paths_match_proto(void) {
    TEST_ASSERT_EQUAL_STRING(rpc_path("SendHeartbeat").c_str(), HEARTBEAT_RPC);
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    publish_heartbeat(1);
    TEST_ASSERT_TRUE(wait_for([] { return grpc_fake_call_count() >= 1; }));
    grpc_fake_call c;
    TEST_ASSERT_TRUE(grpc_fake_get_call(0, &c));
    TEST_ASSERT_EQUAL_STRING(HEARTBEAT_RPC, c.method.c_str());
#ifdef CONFIG_PORTUNUS_MODULE_TYPE_ACCESS_POINT
    TEST_ASSERT_EQUAL_STRING(rpc_path("RequestAccess").c_str(), ACCESS_RPC);
#else
    TEST_ASSERT_EQUAL_STRING(rpc_path("ProvisionCredential").c_str(), PROVISION_RPC);
    TEST_ASSERT_EQUAL_STRING(rpc_path("ListSponsorDoors").c_str(), DOORS_RPC);
#endif
}

/* Lets a held RPC finish after a delay, from another task, while the test
 * itself is blocked in server_comm_deinit(). */
static void release_later(void *) {
    vTaskDelay(pdMS_TO_TICKS(200));
    grpc_fake_release();
    vTaskDelete(NULL);
}

static void start_release_later(void) {
    TEST_ASSERT_EQUAL(pdPASS, xTaskCreate(release_later, "release", 4096, nullptr, 5, nullptr));
}

/* SC-17 (D-T9): deinit removes every subscription, destroys the client, and
 * leaves server_comm ready to init again; a second deinit is a no-op. */
void test_deinit_releases_everything(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    TEST_ASSERT_EQUAL(1, grpc_fake_live_clients());
    TEST_ASSERT_EQUAL(PORTUNUS_OK, server_comm_deinit());
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_subscriber_count());
    TEST_ASSERT_EQUAL(0, grpc_fake_live_clients());
    TEST_ASSERT_EQUAL(PORTUNUS_OK, server_comm_deinit());

    publish_heartbeat(0);                       /* nobody listening: no RPC */
    settle(100);
    TEST_ASSERT_EQUAL_size_t(0, grpc_fake_call_count());

    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());     /* init again works */
    TEST_ASSERT_EQUAL_size_t(SERVER_COMM_SUBSCRIPTION_COUNT, event_bus_fake_subscriber_count());
    TEST_ASSERT_EQUAL(1, grpc_fake_live_clients());
}

/* SC-17 (D-T9, decision 3): a comm task stuck in an RPC past the stop
 * timeout is not force-deleted. deinit reports TIMEOUT and keeps the client;
 * it is already unsubscribed, and a later deinit finishes the job. */
void test_deinit_timeout_leaves_task(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    grpc_fake_hold();
    publish_heartbeat(0);
    TEST_ASSERT_TRUE(grpc_fake_wait_held_call(2000));

    server_comm_set_stop_timeout_for_test(200);
    TEST_ASSERT_EQUAL(PORTUNUS_ERR_TIMEOUT, server_comm_deinit());
    TEST_ASSERT_EQUAL(1, grpc_fake_live_clients());
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_subscriber_count());

    grpc_fake_release();
    TEST_ASSERT_EQUAL(PORTUNUS_OK, server_comm_deinit());
    TEST_ASSERT_EQUAL(0, grpc_fake_live_clients());
}

static std::atomic<int> s_stalls{0};
static void count_stall(void) { s_stalls.fetch_add(1); }

/* FW-OPS-01: a comm task that keeps cycling is never taken for stalled; one
 * wedged in an RPC past the stall limit triggers the stall action (a restart
 * on the device). Checks are run by hand, each standing for the 10 s timer. */
void test_stalled_comm_task_restarts(void) {
    s_stalls = 0;
    server_comm_set_idle_tick_ms_for_test(10);
    server_comm_set_stall_handler_for_test(count_stall, 20 * 1000); /* two checks */
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    for (int i = 0; i < 5; i++) {
        settle(50);                               /* the idle loop advances */
        server_comm_check_stall_for_test();
    }
    TEST_ASSERT_EQUAL(0, s_stalls.load());

    grpc_fake_hold();
    publish_heartbeat(0);
    TEST_ASSERT_TRUE(grpc_fake_wait_held_call(2000));
    /* The heartbeat may have arrived inside the queue wait the last idle
     * check saw, so the stall counts from that check or the next one. */
    server_comm_check_stall_for_test();           /* at most 10 s stalled */
    TEST_ASSERT_EQUAL(0, s_stalls.load());
    server_comm_check_stall_for_test();
    server_comm_check_stall_for_test();           /* 20 s reached by now, once */
    TEST_ASSERT_EQUAL(1, s_stalls.load());
    grpc_fake_release();
}

/* ── Access point ─────────────────────────────────────────────────────────── */

/* Answer one heartbeat so requests carry requested_at. */
static void sync_clock(void) {
    grpc_fake_push_reply(HEARTBEAT_RPC, heartbeat_reply("2026-01-02T03:04:05Z"));
    publish_heartbeat(0);
    TEST_ASSERT_TRUE(wait_for([] { return server_comm_clock_synced(); }));
}

#ifdef CONFIG_PORTUNUS_MODULE_TYPE_ACCESS_POINT

/* Every decision must name the read it answers, or the FSM ignores it
 * (FW-LOG-01); a value no default could produce. */
static constexpr uint32_t CARD_READ_SEQ = 0x5EC0A11u;

static void publish_card(void) {
    portunus_event_t e;
    memset(&e, 0, sizeof e);
    e.id = EVENT_CREDENTIAL_READ;
    e.payload.credential_read.credential = CARD;
    e.payload.credential_read.read_seq   = CARD_READ_SEQ;
    event_bus_publish(&e);
}

/* Card read on a synced clock, so the only RPC is RequestAccess. */
static void assert_denied(const portunus_event_t &e, const char *reason) {
    TEST_ASSERT_EQUAL(EVENT_ACCESS_DENIED, e.id);
    TEST_ASSERT_EQUAL_STRING(reason, e.payload.access_decision.reason);
    TEST_ASSERT_EQUAL_STRING(card_log_id().c_str(), e.payload.access_decision.card_fingerprint);
    TEST_ASSERT_FALSE(e.payload.access_decision.granted);
    TEST_ASSERT_EQUAL_UINT32(CARD_READ_SEQ, e.payload.access_decision.read_seq);
}

/* SC-15 (D-T5): with the comm task stuck in an RPC and its queue full, a
 * further card read is denied at once (comm_busy) and counted as dropped. */
void test_full_queue_denies_card(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    grpc_fake_hold();
    publish_card();                               /* comm task blocks in its RPC */
    TEST_ASSERT_TRUE(grpc_fake_wait_held_call(2000));
    for (int i = 0; i < 8; ++i) publish_card();   /* fills the 8-deep comm queue */
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_count_of(EVENT_ACCESS_DENIED));
    publish_card();                               /* no room: answered immediately */
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_count_of(EVENT_ACCESS_DENIED));
    portunus_event_t e;
    for (size_t i = 0; event_bus_fake_copy(i, &e); ++i) {
        if (e.id == EVENT_ACCESS_DENIED) break;
    }
    TEST_ASSERT_EQUAL_STRING("comm_busy", e.payload.access_decision.reason);
    TEST_ASSERT_EQUAL_UINT32(1, server_comm_dropped_events());
    TEST_ASSERT_EQUAL_UINT32(1, event_bus_lost_events());   /* reported to the bus once */

    grpc_fake_release();                          /* drain before teardown */
    TEST_ASSERT_TRUE(wait_for([] {
        return event_bus_fake_count_of(EVENT_ACCESS_DENIED) >= 1 + 9;
    }, 5000));
}

/* SC-17 (D-T9, decision 2): deinit waits for the card in hand, then answers
 * every card still queued with a deny (shutdown) rather than an RPC. */
void test_deinit_denies_queued_cards(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    sync_clock();
    grpc_fake_hold();
    publish_card();                               /* in hand: blocks in its RPC */
    TEST_ASSERT_TRUE(grpc_fake_wait_held_call(2000));
    for (int i = 0; i < 3; ++i) publish_card();   /* queued behind it */

    start_release_later();
    TEST_ASSERT_EQUAL(PORTUNUS_OK, server_comm_deinit());

    /* One answer for the card in hand (no reply queued: a transport deny),
     * three shutdown denies, and only the one RequestAccess. */
    TEST_ASSERT_EQUAL_size_t(4, event_bus_fake_count_of(EVENT_ACCESS_DENIED));
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_count_of(EVENT_ACCESS_GRANTED));
    size_t shutdown = 0;
    portunus_event_t e;
    for (size_t i = 0; event_bus_fake_copy(i, &e); ++i) {
        if (e.id == EVENT_ACCESS_DENIED &&
            strcmp(e.payload.access_decision.reason, "shutdown") == 0) {
            TEST_ASSERT_EQUAL_STRING(card_log_id().c_str(), e.payload.access_decision.card_fingerprint);
            ++shutdown;
        }
    }
    TEST_ASSERT_EQUAL_size_t(3, shutdown);
    TEST_ASSERT_EQUAL_size_t(1, calls_to(ACCESS_RPC).size());
}

/* SC-04: offline, a card read is answered with one deny (no_network) carrying
 * the log fingerprint, and no RPC. */
void test_offline_card_denied(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    wifi_mgr_fake_set_connected(false);
    publish_card();
    assert_denied(wait_decision(), "no_network");
    TEST_ASSERT_EQUAL_size_t(0, grpc_fake_call_count());
}

/* SC-07: transport failure or reconnect backoff denies with grpc_error. */
void test_transport_failure_denies(void) {
    for (const portunus_err_t err : {PORTUNUS_ERR_HTTP_CONNECT, PORTUNUS_ERR_RECONNECT_BACKOFF}) {
        setUp();
        TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
        sync_clock();
        grpc_fake_reply r;
        r.err = err;
        grpc_fake_push_reply(ACCESS_RPC, r);
        publish_card();
        assert_denied(wait_decision(), "grpc_error");
        tearDown();
    }
}

/* SC-08 */
void test_bad_status_denies(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    sync_clock();
    grpc_fake_reply r;
    r.status = 13;   /* INTERNAL */
    grpc_fake_push_reply(ACCESS_RPC, r);
    publish_card();
    assert_denied(wait_decision(), "grpc_status_error");
}

/* SC-09 */
void test_undecodable_body_denies(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    sync_clock();
    grpc_fake_reply r;
    r.body = {0xFF, 0xFF, 0xFF, 0xFF};
    grpc_fake_push_reply(ACCESS_RPC, r);
    publish_card();
    assert_denied(wait_decision(), "decode_error");
}

#if PORTUNUS_HMAC_ENABLED

/* SC-01: HMAC on with an empty secret refuses to start: no client, no
 * subscriptions, nothing answered. */
void test_empty_secret_refused(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_FAIL, start(""));
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_subscriber_count());
    TEST_ASSERT_EQUAL_INT(0, grpc_fake_live_clients());
    publish_card();
    settle();
    TEST_ASSERT_EQUAL_size_t(0, grpc_fake_call_count());
}

/* SC-10: a grant without a signature, or with one that does not verify, is
 * denied with the signature reason. */
void test_bad_signature_denies(void) {
    const struct { Sig sig; const char *reason; } cases[] = {
        {Sig::MISSING, "missing_response_sig"},
        {Sig::WRONG,   "invalid_response_sig"},
    };
    for (const auto &c : cases) {
        setUp();
        TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
        sync_clock();
        grpc_fake_push_responder(ACCESS_RPC, access_responder(true, "credential_allowed", c.sig));
        publish_card();
        assert_denied(wait_decision(), c.reason);
        tearDown();
    }
}

/* SC-11: a signed grant is published as GRANTED with the log fingerprint and
 * the server's reason; a signed deny keeps the server's reason. */
void test_signed_decisions(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    sync_clock();
    grpc_fake_push_responder(ACCESS_RPC, access_responder(true, "credential_allowed", Sig::VALID));
    publish_card();
    const portunus_event_t e = wait_decision();
    TEST_ASSERT_EQUAL(EVENT_ACCESS_GRANTED, e.id);
    TEST_ASSERT_TRUE(e.payload.access_decision.granted);
    TEST_ASSERT_TRUE(e.payload.access_decision.known);
    TEST_ASSERT_EQUAL_STRING("credential_allowed", e.payload.access_decision.reason);
    TEST_ASSERT_EQUAL_STRING(card_log_id().c_str(), e.payload.access_decision.card_fingerprint);
    TEST_ASSERT_EQUAL_UINT32(CARD_READ_SEQ, e.payload.access_decision.read_seq);

    tearDown();
    setUp();
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    sync_clock();
    grpc_fake_push_responder(ACCESS_RPC, access_responder(false, "credential_not_found", Sig::VALID));
    publish_card();
    const portunus_event_t d = wait_decision();
    TEST_ASSERT_EQUAL(EVENT_ACCESS_DENIED, d.id);
    TEST_ASSERT_EQUAL_STRING("credential_not_found", d.payload.access_decision.reason);
    TEST_ASSERT_EQUAL_UINT32(CARD_READ_SEQ, d.payload.access_decision.read_seq);
}

/* SC-14: requested_at is empty while the clock has never synced (the forced
 * pre-access heartbeat failed) and populated once it has. */
void test_requested_at_needs_sync(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    grpc_fake_push_responder(ACCESS_RPC, access_responder(false, "denied", Sig::VALID));
    publish_card();                                        /* pre-access heartbeat fails */
    wait_decision();
    auto access = calls_to(ACCESS_RPC);
    TEST_ASSERT_EQUAL_size_t(1, access.size());
    TEST_ASSERT_EQUAL_STRING("", decode_access(access[0]).requested_at);
    TEST_ASSERT_EQUAL_size_t(1, calls_to(HEARTBEAT_RPC).size());

    tearDown();
    setUp();
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    sync_clock();
    grpc_fake_push_responder(ACCESS_RPC, access_responder(false, "denied", Sig::VALID));
    publish_card();
    wait_decision();
    access = calls_to(ACCESS_RPC);
    TEST_ASSERT_EQUAL_size_t(1, access.size());
    const portunus_v1_AccessRequest req = decode_access(access[0]);
    struct timeval tv;
    TEST_ASSERT_TRUE_MESSAGE(proto_parse_server_time(req.requested_at, &tv), req.requested_at);
}

/* PROTO-19: the firmware's mbedTLS HMAC of every heartbeat projection in
 * proto/testdata/hmac_vectors.txt equals its HMAC column, which the Go
 * server's tests also check; and a real heartbeat is signed over all its
 * fields, echoing the challenge the server's last reply carried
 * (SRV-DEV-03, SRV-DEV-04). */
void test_request_hmac_matches_shared_vectors(void) {
    FILE *f = fopen(PORTUNUS_HMAC_VECTORS, "r");
    TEST_ASSERT_NOT_NULL_MESSAGE(f, PORTUNUS_HMAC_VECTORS);
    char line[1024], key[128] = "";
    int checked = 0;
    while (fgets(line, sizeof line, f) != nullptr) {
        if (sscanf(line, "key %127s", key) == 1) continue;
        if (strncmp(line, "heartbeat ", 10) != 0) continue;
        /* The last two fields are the projection and its HMAC. */
        std::vector<std::string> tok;
        for (char *t = strtok(line, " \n"); t != nullptr; t = strtok(nullptr, " \n")) tok.emplace_back(t);
        TEST_ASSERT_TRUE(tok.size() >= 3);
        TEST_ASSERT_EQUAL_STRING(tok[tok.size() - 1].c_str(), hmac_hex(tok[tok.size() - 2], key).c_str());
        ++checked;
    }
    fclose(f);
    TEST_ASSERT_EQUAL_STRING(SECRET, key);
    TEST_ASSERT_TRUE(checked > 0);

    const std::vector<uint8_t> challenge = {0xde, 0xad, 0xbe, 0xef, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11};
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start(key));
    grpc_fake_push_reply(HEARTBEAT_RPC, heartbeat_reply("2026-01-02T03:04:05Z", challenge));
    publish_heartbeat(0);
    TEST_ASSERT_TRUE(wait_for([] { return calls_to(HEARTBEAT_RPC).size() >= 1; }));
    settle(100);
    publish_heartbeat(1);
    TEST_ASSERT_TRUE(wait_for([] { return calls_to(HEARTBEAT_RPC).size() >= 2; }));

    const auto calls = calls_to(HEARTBEAT_RPC);
    TEST_ASSERT_EQUAL_size_t(0, decode_heartbeat(calls[0]).challenge.size); /* none after boot */
    for (const grpc_fake_call &c : calls) {
        const portunus_v1_HeartbeatRequest r = decode_heartbeat(c);
        proto_heartbeat_fields hf = {};
        hf.module_id = r.module_id;            hf.sequence = r.sequence;
        hf.uptime_s = r.uptime_s;              hf.firmware_version = r.firmware_version;
        hf.ip = r.ip;                          hf.door_closed = r.has_door_closed ? r.door_closed : PROTO_ABSENT;
        hf.has_rssi = r.has_rssi_dbm;          hf.rssi_dbm = r.rssi_dbm;
        hf.free_heap_bytes = r.free_heap_bytes;
        hf.reader_ok = r.has_reader_ok ? r.reader_ok : PROTO_ABSENT;
        hf.strike_ok = r.has_strike_ok ? r.strike_ok : PROTO_ABSENT;
        hf.dropped_events = r.dropped_events;  hf.challenge = r.challenge.bytes;
        hf.challenge_len = r.challenge.size;
        char proj[PROTO_HEARTBEAT_PROJECTION_CAP];
        TEST_ASSERT_TRUE(proto_heartbeat_projection(proj, sizeof proj, hf));
        TEST_ASSERT_EQUAL_STRING(hmac_hex(proj, key).c_str(), c.sig.c_str());
    }
    const portunus_v1_HeartbeatRequest second = decode_heartbeat(calls[1]);
    TEST_ASSERT_EQUAL_size_t(challenge.size(), second.challenge.size);
    TEST_ASSERT_EQUAL_MEMORY(challenge.data(), second.challenge.bytes, challenge.size());
}

#else  /* !PORTUNUS_HMAC_ENABLED */

/* SC-12: without HMAC (dev only) a grant needs no signature, and requests
 * carry none: such doors trust TLS alone. */
void test_no_hmac_grant_trusts_tls(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start(""));
    sync_clock();
    grpc_fake_push_responder(ACCESS_RPC, access_responder(true, "credential_allowed", Sig::MISSING));
    publish_card();
    const portunus_event_t e = wait_decision();
    TEST_ASSERT_EQUAL(EVENT_ACCESS_GRANTED, e.id);
    for (const auto &c : calls_to(ACCESS_RPC)) TEST_ASSERT_EQUAL_STRING("", c.sig.c_str());
}

#endif /* PORTUNUS_HMAC_ENABLED */
#endif /* CONFIG_PORTUNUS_MODULE_TYPE_ACCESS_POINT */

/* ── Provisioning console ─────────────────────────────────────────────────── */

#ifdef CONFIG_PORTUNUS_MODULE_TYPE_PROVISIONING_CONSOLE

static const uint8_t SPONSOR_UID[] = {0x04, 0x5A, 0x5A, 0x01};

static void publish_provision_request(void) {
    portunus_event_t e;
    memset(&e, 0, sizeof e);
    e.id = EVENT_PROVISION_REQUEST;
    memcpy(e.payload.provision_request.credential_uid, CARD.uid, CARD.uid_len);
    e.payload.provision_request.credential_uid_len = CARD.uid_len;
    memcpy(e.payload.provision_request.sponsor_uid, SPONSOR_UID, sizeof SPONSOR_UID);
    e.payload.provision_request.sponsor_uid_len = sizeof SPONSOR_UID;
    event_bus_publish(&e);
}

static portunus_v1_ProvisionCredentialRequest decode_provision(const grpc_fake_call &call) {
    portunus_v1_ProvisionCredentialRequest req = portunus_v1_ProvisionCredentialRequest_init_zero;
    pb_istream_t is = pb_istream_from_buffer(call.request.data(), call.request.size());
    TEST_ASSERT_TRUE(pb_decode(&is, portunus_v1_ProvisionCredentialRequest_fields, &req));
    return req;
}

static portunus_event_t wait_provision_result(void) {
    TEST_ASSERT_TRUE_MESSAGE(wait_for([] {
        return event_bus_fake_count_of(EVENT_PROVISION_SUCCESS) +
               event_bus_fake_count_of(EVENT_PROVISION_FAILED) >= 1;
    }), "no provision result published");
    portunus_event_t e;
    for (size_t i = 0; event_bus_fake_copy(i, &e); ++i) {
        if (e.id == EVENT_PROVISION_SUCCESS || e.id == EVENT_PROVISION_FAILED) return e;
    }
    TEST_FAIL();
    return e;
}

/* SC-06 (F3): offline, a provision request is answered at once with
 * COMM_ERROR instead of leaving the console to time out. */
void test_offline_provision_fails_fast(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    wifi_mgr_fake_set_connected(false);
    publish_provision_request();
    const portunus_event_t e = wait_provision_result();
    TEST_ASSERT_EQUAL(EVENT_PROVISION_FAILED, e.id);
    TEST_ASSERT_EQUAL(PROVISION_RESULT_COMM_ERROR, e.payload.provision_result.reason);
    TEST_ASSERT_EQUAL_size_t(0, grpc_fake_call_count());
}

/* SC-15 (D-T5): with the comm task stuck and its queue full, a further
 * provision request fails at once with COMM_ERROR instead of leaving the
 * console to wait out its capture timeout. */
void test_full_queue_fails_provision_fast(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    grpc_fake_hold();
    publish_provision_request();
    TEST_ASSERT_TRUE(grpc_fake_wait_held_call(2000));
    for (int i = 0; i < 8; ++i) publish_provision_request();
    TEST_ASSERT_EQUAL_size_t(0, event_bus_fake_count_of(EVENT_PROVISION_FAILED));
    publish_provision_request();
    TEST_ASSERT_EQUAL_size_t(1, event_bus_fake_count_of(EVENT_PROVISION_FAILED));
    portunus_event_t e;
    for (size_t i = 0; event_bus_fake_copy(i, &e); ++i) {
        if (e.id == EVENT_PROVISION_FAILED) break;
    }
    TEST_ASSERT_EQUAL(PROVISION_RESULT_COMM_ERROR, e.payload.provision_result.reason);
    TEST_ASSERT_EQUAL_STRING("comm_busy", e.payload.provision_result.detail);
    TEST_ASSERT_EQUAL_UINT32(1, server_comm_dropped_events());
    TEST_ASSERT_EQUAL_UINT32(1, event_bus_lost_events());   /* reported to the bus once */

    grpc_fake_release();
    TEST_ASSERT_TRUE(wait_for([] {
        return event_bus_fake_count_of(EVENT_PROVISION_FAILED) >= 1 + 9;
    }, 5000));
}

/* SC-17 (D-T9, decision 2): provision requests still queued at deinit fail
 * with COMM_ERROR (shutdown) instead of leaving the console waiting. */
void test_deinit_fails_queued_provisions(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    grpc_fake_hold();
    publish_provision_request();
    TEST_ASSERT_TRUE(grpc_fake_wait_held_call(2000));
    for (int i = 0; i < 3; ++i) publish_provision_request();

    start_release_later();
    TEST_ASSERT_EQUAL(PORTUNUS_OK, server_comm_deinit());

    TEST_ASSERT_EQUAL_size_t(4, event_bus_fake_count_of(EVENT_PROVISION_FAILED));
    size_t shutdown = 0;
    portunus_event_t e;
    for (size_t i = 0; event_bus_fake_copy(i, &e); ++i) {
        if (e.id == EVENT_PROVISION_FAILED &&
            strcmp(e.payload.provision_result.detail, "shutdown") == 0) {
            TEST_ASSERT_EQUAL(PROVISION_RESULT_COMM_ERROR, e.payload.provision_result.reason);
            ++shutdown;
        }
    }
    TEST_ASSERT_EQUAL_size_t(3, shutdown);
    TEST_ASSERT_EQUAL_size_t(1, calls_to(PROVISION_RPC).size());
}

/* The provision path end to end: the request carries both raw UIDs, a fresh
 * 16-byte nonce and requested_at, all signed in the sponsor projection; an
 * ENROLLED reply succeeds; a transport failure is a COMM_ERROR. */
void test_provision_round_trip(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    portunus_v1_ProvisionCredentialResponse r = portunus_v1_ProvisionCredentialResponse_init_zero;
    r.status = portunus_v1_ProvisionStatus_PROVISION_STATUS_ENROLLED;
    snprintf(r.credential_id, sizeof r.credential_id, "%s", "11111111-2222-3333-4444-555555555555");
    grpc_fake_reply reply;
    reply.body = encode(portunus_v1_ProvisionCredentialResponse_fields, r);
    grpc_fake_push_reply(PROVISION_RPC, reply);
    publish_provision_request();
    portunus_event_t e = wait_provision_result();
    TEST_ASSERT_EQUAL(EVENT_PROVISION_SUCCESS, e.id);
    TEST_ASSERT_EQUAL(PROVISION_RESULT_ENROLLED, e.payload.provision_result.reason);
    TEST_ASSERT_EQUAL_STRING("11111111-2222-3333-4444-555555555555",
                             e.payload.provision_result.credential_id);

    const std::vector<grpc_fake_call> calls = calls_to(PROVISION_RPC);
    TEST_ASSERT_EQUAL_size_t(1, calls.size());
    const portunus_v1_ProvisionCredentialRequest req = decode_provision(calls[0]);
    TEST_ASSERT_EQUAL_size_t(sizeof SPONSOR_UID, req.sponsor_credential_uid.size);
    TEST_ASSERT_EQUAL_HEX8_ARRAY(SPONSOR_UID, req.sponsor_credential_uid.bytes, sizeof SPONSOR_UID);
    TEST_ASSERT_EQUAL_size_t(CARD.uid_len, req.credential_uid.size);
    TEST_ASSERT_EQUAL_size_t(16, req.nonce.size);
    char nonce_hex[33];
    TEST_ASSERT_TRUE(proto_hex_lower(req.nonce.bytes, req.nonce.size, nonce_hex, sizeof nonce_hex));
    const std::string proj = std::string("provision|door-001|045a5a01|04a32b1c|") + nonce_hex + "|" + req.requested_at;
    TEST_ASSERT_EQUAL_STRING(hmac_hex(proj).c_str(), calls[0].sig.c_str());

    tearDown();
    setUp();
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    publish_provision_request();                           /* nothing scripted */
    e = wait_provision_result();
    TEST_ASSERT_EQUAL(EVENT_PROVISION_FAILED, e.id);
    TEST_ASSERT_EQUAL(PROVISION_RESULT_COMM_ERROR, e.payload.provision_result.reason);
}


/* ── Sponsor door list (PEU door picker, audit Q12) ───────────────────────── */

static const uint8_t DOORS_DIGEST[16] = {0xd1, 0xd2, 0xd3, 0xd4, 0xd5, 0xd6, 0xd7, 0xd8,
                                         0xd9, 0xda, 0xdb, 0xdc, 0xdd, 0xde, 0xdf, 0xe0};

static void publish_doors_request(uint32_t seq) {
    portunus_event_t e;
    memset(&e, 0, sizeof e);
    e.id = EVENT_SPONSOR_DOORS_REQUEST;
    memcpy(e.payload.sponsor_doors_request.sponsor_uid, SPONSOR_UID, sizeof SPONSOR_UID);
    e.payload.sponsor_doors_request.sponsor_uid_len = sizeof SPONSOR_UID;
    e.payload.sponsor_doors_request.seq = seq;
    event_bus_publish(&e);
}

static portunus_v1_SponsorDoorsRequest decode_doors(const grpc_fake_call &call) {
    portunus_v1_SponsorDoorsRequest req = portunus_v1_SponsorDoorsRequest_init_zero;
    pb_istream_t is = pb_istream_from_buffer(call.request.data(), call.request.size());
    TEST_ASSERT_TRUE(pb_decode(&is, portunus_v1_SponsorDoorsRequest_fields, &req));
    return req;
}

/* Answers ListSponsorDoors as the server would, signing over the request's
 * nonce; WRONG signs a different list than it sends. */
static grpc_fake_responder doors_responder(int status, std::vector<std::string> names,
                                           bool with_digest, Sig sig) {
    return [status, names, with_digest, sig](const grpc_fake_call &call) {
        portunus_v1_SponsorDoorsRequest req = portunus_v1_SponsorDoorsRequest_init_zero;
        pb_istream_t is = pb_istream_from_buffer(call.request.data(), call.request.size());
        pb_decode(&is, portunus_v1_SponsorDoorsRequest_fields, &req);

        portunus_v1_SponsorDoorsResponse r = portunus_v1_SponsorDoorsResponse_init_zero;
        r.known  = true;
        r.status = static_cast<portunus_v1_SponsorDoorsStatus>(status);
        r.doors_count = static_cast<pb_size_t>(names.size());
        for (size_t i = 0; i < names.size(); ++i) {
            snprintf(r.doors[i].name, sizeof r.doors[i].name, "%s", names[i].c_str());
        }
        if (with_digest) {
            r.doors_digest.size = sizeof DOORS_DIGEST;
            memcpy(r.doors_digest.bytes, DOORS_DIGEST, sizeof DOORS_DIGEST);
        }
        grpc_fake_reply reply;
        reply.body = encode(portunus_v1_SponsorDoorsResponse_fields, r);

        char nonce_hex[33];
        proto_hex_lower(req.nonce.bytes, req.nonce.size, nonce_hex, sizeof nonce_hex);
        std::vector<std::string> signed_names = names;
        if (sig == Sig::WRONG) signed_names.push_back("Vault");
        std::vector<const char *> ptrs;
        for (const std::string &n : signed_names) ptrs.push_back(n.c_str());
        static char proj[PROTO_SPONSOR_DOORS_RESP_CAP];
        sponsor_doors_response_projection(proj, sizeof proj, req.module_id, nonce_hex, status,
                                          r.doors_digest.bytes, r.doors_digest.size, false,
                                          ptrs.data(), ptrs.size());
        if (sig != Sig::MISSING) reply.sig = hmac_hex(proj);
        return reply;
    };
}

static event_sponsor_doors_result_t wait_doors_result(void) {
    TEST_ASSERT_TRUE_MESSAGE(wait_for([] {
        return event_bus_fake_count_of(EVENT_SPONSOR_DOORS_RESULT) >= 1;
    }), "no door list result published");
    portunus_event_t e;
    for (size_t i = 0; event_bus_fake_copy(i, &e); ++i) {
        if (e.id == EVENT_SPONSOR_DOORS_RESULT) return e.payload.sponsor_doors_result;
    }
    TEST_FAIL();
    return {};
}

/* A signed list reaches the picker: the request carries the sponsor's raw
 * UID, a fresh nonce and its signature; the names and digest land in the
 * door_list slot under the request's seq. */
void test_door_list_round_trip(void) {
    door_list_clear();
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    sync_clock();
    grpc_fake_push_responder(DOORS_RPC, doors_responder(1, {"Front", "Workshop", "Server-room"},
                                                        true, Sig::VALID));
    publish_doors_request(7);
    const event_sponsor_doors_result_t res = wait_doors_result();
    TEST_ASSERT_EQUAL_UINT32(7, res.seq);
    TEST_ASSERT_EQUAL(SPONSOR_DOORS_RESULT_OK, res.reason);
    TEST_ASSERT_EQUAL_UINT8(3, res.count);

    door_list_t list{};
    TEST_ASSERT_TRUE(door_list_get(7, &list));
    TEST_ASSERT_EQUAL_UINT8(3, list.count);
    TEST_ASSERT_EQUAL_STRING("Front", list.names[0]);
    TEST_ASSERT_EQUAL_STRING("Server-room", list.names[2]);
    TEST_ASSERT_EQUAL_HEX8_ARRAY(DOORS_DIGEST, list.digest, sizeof DOORS_DIGEST);

    const std::vector<grpc_fake_call> calls = calls_to(DOORS_RPC);
    TEST_ASSERT_EQUAL_size_t(1, calls.size());
    const portunus_v1_SponsorDoorsRequest req = decode_doors(calls[0]);
    TEST_ASSERT_EQUAL_HEX8_ARRAY(SPONSOR_UID, req.sponsor_credential_uid.bytes, sizeof SPONSOR_UID);
    TEST_ASSERT_EQUAL_size_t(16, req.nonce.size);
    TEST_ASSERT_NOT_EQUAL(0, strlen(req.requested_at));
    char nonce_hex[33];
    TEST_ASSERT_TRUE(proto_hex_lower(req.nonce.bytes, req.nonce.size, nonce_hex, sizeof nonce_hex));
    const std::string proj = std::string("sponsor_doors|door-001|045a5a01|") + nonce_hex + "|" + req.requested_at;
    TEST_ASSERT_EQUAL_STRING(hmac_hex(proj).c_str(), calls[0].sig.c_str());
}

/* A list the server did not sign never reaches the picker: a missing
 * signature, or one over a different list, is a COMM_ERROR and the slot
 * stays empty. */
void test_door_list_needs_signature(void) {
    for (const Sig sig : {Sig::MISSING, Sig::WRONG}) {
        tearDown();
        setUp();
        door_list_clear();
        TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
        sync_clock();
        grpc_fake_push_responder(DOORS_RPC, doors_responder(1, {"Front"}, true, sig));
        publish_doors_request(9);
        const event_sponsor_doors_result_t res = wait_doors_result();
        TEST_ASSERT_EQUAL(SPONSOR_DOORS_RESULT_COMM_ERROR, res.reason);
        door_list_t list{};
        TEST_ASSERT_FALSE(door_list_get(9, &list));
    }
}

/* Refusals keep their reason; an OK list without a digest cannot be picked
 * from; no reply at all is a COMM_ERROR. */
void test_door_list_refusals(void) {
    struct Case { int status; bool digest; bool scripted; sponsor_doors_result_reason_t want; };
    const Case cases[] = {
        {3, false, true,  SPONSOR_DOORS_RESULT_SPONSOR_NOT_ACTIVE},
        {2, false, true,  SPONSOR_DOORS_RESULT_UNAUTHORIZED},
        {0, false, true,  SPONSOR_DOORS_RESULT_COMM_ERROR},
        {1, false, true,  SPONSOR_DOORS_RESULT_COMM_ERROR},
        {1, true,  false, SPONSOR_DOORS_RESULT_COMM_ERROR},
    };
    for (const Case &c : cases) {
        tearDown();
        setUp();
        TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
        sync_clock();
        if (c.scripted) {
            grpc_fake_push_responder(DOORS_RPC, doors_responder(c.status, {}, c.digest, Sig::VALID));
        }
        publish_doors_request(3);
        TEST_ASSERT_EQUAL(c.want, wait_doors_result().reason);
    }
}

/* Offline, a door list request is answered at once with COMM_ERROR. */
void test_offline_door_list_fails_fast(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    wifi_mgr_fake_set_connected(false);
    publish_doors_request(4);
    const event_sponsor_doors_result_t res = wait_doors_result();
    TEST_ASSERT_EQUAL_UINT32(4, res.seq);
    TEST_ASSERT_EQUAL(SPONSOR_DOORS_RESULT_COMM_ERROR, res.reason);
    TEST_ASSERT_EQUAL_size_t(0, grpc_fake_call_count());
}

/* A provision request with a pick carries the mask and digest, and signs
 * the pick projection, so neither can be changed on the way. */
void test_provision_carries_pick(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    sync_clock();
    portunus_event_t e;
    memset(&e, 0, sizeof e);
    e.id = EVENT_PROVISION_REQUEST;
    memcpy(e.payload.provision_request.credential_uid, CARD.uid, CARD.uid_len);
    e.payload.provision_request.credential_uid_len = CARD.uid_len;
    memcpy(e.payload.provision_request.sponsor_uid, SPONSOR_UID, sizeof SPONSOR_UID);
    e.payload.provision_request.sponsor_uid_len = sizeof SPONSOR_UID;
    e.payload.provision_request.has_pick  = true;
    e.payload.provision_request.door_mask = 0x5;
    memcpy(e.payload.provision_request.doors_digest, DOORS_DIGEST, sizeof DOORS_DIGEST);
    event_bus_publish(&e);
    (void)wait_provision_result();

    const std::vector<grpc_fake_call> calls = calls_to(PROVISION_RPC);
    TEST_ASSERT_EQUAL_size_t(1, calls.size());
    const portunus_v1_ProvisionCredentialRequest req = decode_provision(calls[0]);
    TEST_ASSERT_EQUAL_HEX32(0x5, req.door_mask);
    TEST_ASSERT_EQUAL_size_t(sizeof DOORS_DIGEST, req.doors_digest.size);
    TEST_ASSERT_EQUAL_HEX8_ARRAY(DOORS_DIGEST, req.doors_digest.bytes, sizeof DOORS_DIGEST);
    char nonce_hex[33];
    TEST_ASSERT_TRUE(proto_hex_lower(req.nonce.bytes, req.nonce.size, nonce_hex, sizeof nonce_hex));
    const std::string proj = std::string("provision|door-001|045a5a01|04a32b1c|") + nonce_hex + "|" +
                             req.requested_at + "|5|d1d2d3d4d5d6d7d8d9dadbdcdddedfe0";
    TEST_ASSERT_EQUAL_STRING(hmac_hex(proj).c_str(), calls[0].sig.c_str());
}

/* GRPC-OPS-01: the server answers an unknown module NOT_FOUND on both
 * calls; the console reads it as "not commissioned", not a comm error. */
void test_unknown_module_is_not_commissioned(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    grpc_fake_reply nf;
    nf.status = 5;   /* NOT_FOUND */
    grpc_fake_push_reply(PROVISION_RPC, nf);
    publish_provision_request();
    portunus_event_t e = wait_provision_result();
    TEST_ASSERT_EQUAL(EVENT_PROVISION_FAILED, e.id);
    TEST_ASSERT_EQUAL(PROVISION_RESULT_NOT_COMMISSIONED, e.payload.provision_result.reason);

    grpc_fake_push_reply(DOORS_RPC, nf);
    publish_doors_request(11);
    TEST_ASSERT_EQUAL(SPONSOR_DOORS_RESULT_UNAUTHORIZED, wait_doors_result().reason);

    /* Any other non-OK status stays a comm error. */
    tearDown();
    setUp();
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    grpc_fake_reply bad;
    bad.status = 7;  /* PERMISSION_DENIED */
    grpc_fake_push_reply(PROVISION_RPC, bad);
    publish_provision_request();
    e = wait_provision_result();
    TEST_ASSERT_EQUAL(PROVISION_RESULT_COMM_ERROR, e.payload.provision_result.reason);
}

/* The server's DOORS_CHANGED reaches the console as its own reason. */
void test_provision_doors_changed(void) {
    TEST_ASSERT_EQUAL(PORTUNUS_OK, start());
    portunus_v1_ProvisionCredentialResponse r = portunus_v1_ProvisionCredentialResponse_init_zero;
    r.status = portunus_v1_ProvisionStatus_PROVISION_STATUS_DOORS_CHANGED;
    grpc_fake_reply reply;
    reply.body = encode(portunus_v1_ProvisionCredentialResponse_fields, r);
    grpc_fake_push_reply(PROVISION_RPC, reply);
    publish_provision_request();
    const portunus_event_t e = wait_provision_result();
    TEST_ASSERT_EQUAL(EVENT_PROVISION_FAILED, e.id);
    TEST_ASSERT_EQUAL(PROVISION_RESULT_DOORS_CHANGED, e.payload.provision_result.reason);
}

#endif /* CONFIG_PORTUNUS_MODULE_TYPE_PROVISIONING_CONSOLE */

extern "C" void app_main(void) {
    UNITY_BEGIN();
    RUN_TEST(test_second_init_refused);
    RUN_TEST(test_subscriptions);
    RUN_TEST(test_offline_heartbeat_is_dropped);
    RUN_TEST(test_heartbeat_syncs_clock);
    RUN_TEST(test_heartbeat_reports_health);
    RUN_TEST(test_keepalive_ping_when_idle);
    RUN_TEST(test_no_keepalive_when_disconnected);
    RUN_TEST(test_keepalive_counts_from_last_activity);
    RUN_TEST(test_failed_keepalive_is_retried_next_interval);
    RUN_TEST(test_rpc_paths_match_proto);
    RUN_TEST(test_deinit_releases_everything);
    RUN_TEST(test_deinit_timeout_leaves_task);
    RUN_TEST(test_stalled_comm_task_restarts);
#ifdef CONFIG_PORTUNUS_MODULE_TYPE_ACCESS_POINT
    RUN_TEST(test_offline_card_denied);
    RUN_TEST(test_full_queue_denies_card);
    RUN_TEST(test_deinit_denies_queued_cards);
    RUN_TEST(test_transport_failure_denies);
    RUN_TEST(test_bad_status_denies);
    RUN_TEST(test_undecodable_body_denies);
#if PORTUNUS_HMAC_ENABLED
    RUN_TEST(test_empty_secret_refused);
    RUN_TEST(test_bad_signature_denies);
    RUN_TEST(test_signed_decisions);
    RUN_TEST(test_requested_at_needs_sync);
    RUN_TEST(test_request_hmac_matches_shared_vectors);
#else
    RUN_TEST(test_no_hmac_grant_trusts_tls);
#endif
#endif
#ifdef CONFIG_PORTUNUS_MODULE_TYPE_PROVISIONING_CONSOLE
    RUN_TEST(test_offline_provision_fails_fast);
    RUN_TEST(test_full_queue_fails_provision_fast);
    RUN_TEST(test_deinit_fails_queued_provisions);
    RUN_TEST(test_provision_round_trip);
    RUN_TEST(test_door_list_round_trip);
    RUN_TEST(test_door_list_needs_signature);
    RUN_TEST(test_door_list_refusals);
    RUN_TEST(test_offline_door_list_fails_fast);
    RUN_TEST(test_provision_carries_pick);
    RUN_TEST(test_provision_doors_changed);
    RUN_TEST(test_unknown_module_is_not_commissioned);
#endif
    exit(UNITY_END());
}
