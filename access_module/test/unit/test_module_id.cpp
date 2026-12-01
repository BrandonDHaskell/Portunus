/* Unit tier: module ID formatting (components/portunus_nvs/src/module_id.cpp). */

#include "unity.h"
#include "module_id.hpp"

#include <string.h>

void setUp(void) {}
void tearDown(void) {}

/* MID-01: "pm-" + twelve lowercase hex digits of the base MAC. */
void test_formats_prefix_and_lowercase_hex(void) {
    const uint8_t mac[6] = {0xDC, 0xB4, 0xD9, 0x14, 0x25, 0x18};
    char out[PORTUNUS_MODULE_ID_LEN];
    TEST_ASSERT_TRUE(portunus_format_module_id(mac, out, sizeof out));
    TEST_ASSERT_EQUAL_STRING("pm-dcb4d9142518", out);
    TEST_ASSERT_EQUAL_size_t(PORTUNUS_MODULE_ID_LEN - 1, strlen(out));
}

/* MID-02: leading zero bytes keep their digits (fixed width). */
void test_fixed_width(void) {
    const uint8_t mac[6] = {0x00, 0x01, 0x0A, 0xF0, 0x00, 0x00};
    char out[32];
    TEST_ASSERT_TRUE(portunus_format_module_id(mac, out, sizeof out));
    TEST_ASSERT_EQUAL_STRING("pm-00010af00000", out);
}

/* MID-03: a buffer one byte short, or null arguments, fail and leave an
 * empty string rather than a truncated ID. */
void test_rejects_short_buffer_and_null(void) {
    const uint8_t mac[6] = {1, 2, 3, 4, 5, 6};
    char out[PORTUNUS_MODULE_ID_LEN];
    memset(out, 'X', sizeof out);
    TEST_ASSERT_FALSE(portunus_format_module_id(mac, out, PORTUNUS_MODULE_ID_LEN - 1));
    TEST_ASSERT_EQUAL_STRING("", out);
    TEST_ASSERT_FALSE(portunus_format_module_id(nullptr, out, sizeof out));
    TEST_ASSERT_EQUAL_STRING("", out);
    TEST_ASSERT_FALSE(portunus_format_module_id(mac, nullptr, sizeof out));
    TEST_ASSERT_FALSE(portunus_format_module_id(mac, out, 0));
}

/* MID-04: the ID fits every buffer the firmware copies it into (the
 * nanopb module_id fields are max_size:33). */
void test_fits_proto_field(void) {
    TEST_ASSERT_TRUE(PORTUNUS_MODULE_ID_LEN <= 33);
}

int main(void) {
    UNITY_BEGIN();
    RUN_TEST(test_formats_prefix_and_lowercase_hex);
    RUN_TEST(test_fixed_width);
    RUN_TEST(test_rejects_short_buffer_and_null);
    RUN_TEST(test_fits_proto_field);
    return UNITY_END();
}
