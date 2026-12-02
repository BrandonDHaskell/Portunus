/* Unit tier: module ID derivation (components/portunus_nvs/src/module_id.cpp).
 *
 * The host has no SHA-256 here, so this tier checks the two pure halves
 * against proto/testdata/module_id_vectors.txt: the hash input, and the ID
 * formatted from the vector's digest. The component tier (test_nvs_main.cpp)
 * checks the whole derivation with mbedTLS on the same vectors. */

#include "unity.h"
#include "module_id.hpp"

#include <stdio.h>
#include <string.h>

void setUp(void) {}
void tearDown(void) {}

namespace {

struct Vector {
    char prefix[8];
    char mac_hex[16];
    char input[32];
    char digest_hex[72];
    char id[32];
};

bool hex_to_bytes(const char *hex, uint8_t *out, size_t n)
{
    if (strlen(hex) != n * 2) {
        return false;
    }
    for (size_t i = 0; i < n; ++i) {
        unsigned v = 0;
        if (sscanf(hex + 2 * i, "%2x", &v) != 1) {
            return false;
        }
        out[i] = static_cast<uint8_t>(v);
    }
    return true;
}

int load_vectors(Vector *v, int max)
{
    FILE *f = fopen(PORTUNUS_MODULE_ID_VECTORS, "r");
    TEST_ASSERT_NOT_NULL_MESSAGE(f, PORTUNUS_MODULE_ID_VECTORS);
    char line[256];
    int n = 0;
    while (fgets(line, sizeof line, f) != nullptr && n < max) {
        if (line[0] == '#' || line[0] == '\n') {
            continue;
        }
        Vector &x = v[n];
        TEST_ASSERT_EQUAL_INT_MESSAGE(5, sscanf(line, "%7s %15s %31s %71s %31s", x.prefix,
                                                x.mac_hex, x.input, x.digest_hex, x.id),
                                      line);
        ++n;
    }
    fclose(f);
    return n;
}

Vector g_vectors[32];
int g_count = 0;

}  // namespace

/* MID-01: every vector's hash input is "{prefix}|{mac_hex}". */
void test_hash_input_matches_vectors(void)
{
    TEST_ASSERT_GREATER_OR_EQUAL_INT(10, g_count);
    for (int i = 0; i < g_count; ++i) {
        const Vector &x = g_vectors[i];
        uint8_t mac[6];
        TEST_ASSERT_TRUE(hex_to_bytes(x.mac_hex, mac, sizeof mac));
        char out[PORTUNUS_MODULE_ID_INPUT_LEN];
        TEST_ASSERT_TRUE(portunus_module_id_hash_input(x.prefix, mac, out, sizeof out));
        TEST_ASSERT_EQUAL_STRING(x.input, out);
    }
}

/* MID-02: every vector's ID is the prefix plus the first 12 hex digits of
 * its digest, at a fixed width. */
void test_id_matches_vectors(void)
{
    for (int i = 0; i < g_count; ++i) {
        const Vector &x = g_vectors[i];
        uint8_t digest[PORTUNUS_MODULE_ID_DIGEST_LEN];
        TEST_ASSERT_TRUE(hex_to_bytes(x.digest_hex, digest, sizeof digest));
        char out[PORTUNUS_MODULE_ID_LEN];
        TEST_ASSERT_TRUE(portunus_format_module_id(x.prefix, digest, out, sizeof out));
        TEST_ASSERT_EQUAL_STRING(x.id, out);
        TEST_ASSERT_EQUAL_size_t(PORTUNUS_MODULE_ID_LEN - 1, strlen(out));
    }
}

/* MID-03: an unknown prefix, a buffer one byte short, or a null argument
 * fails and leaves an empty string rather than a partial ID. */
void test_rejects_bad_arguments(void)
{
    const uint8_t bytes[PORTUNUS_MODULE_ID_DIGEST_LEN] = {1, 2, 3, 4, 5, 6};
    char out[PORTUNUS_MODULE_ID_LEN];

    memset(out, 'X', sizeof out);
    TEST_ASSERT_FALSE(portunus_format_module_id("xx", bytes, out, sizeof out));
    TEST_ASSERT_EQUAL_STRING("", out);
    TEST_ASSERT_FALSE(portunus_format_module_id("acx", bytes, out, sizeof out));
    TEST_ASSERT_FALSE(portunus_format_module_id(nullptr, bytes, out, sizeof out));
    TEST_ASSERT_FALSE(portunus_format_module_id("ac", nullptr, out, sizeof out));
    memset(out, 'X', sizeof out);
    TEST_ASSERT_FALSE(portunus_format_module_id("ac", bytes, out, PORTUNUS_MODULE_ID_LEN - 1));
    TEST_ASSERT_EQUAL_STRING("", out);
    TEST_ASSERT_FALSE(portunus_format_module_id("ac", bytes, nullptr, sizeof out));
    TEST_ASSERT_FALSE(portunus_format_module_id("ac", bytes, out, 0));

    char in[PORTUNUS_MODULE_ID_INPUT_LEN];
    memset(in, 'X', sizeof in);
    TEST_ASSERT_FALSE(portunus_module_id_hash_input("pm", bytes, in, sizeof in - 1));
    TEST_ASSERT_EQUAL_STRING("", in);
    TEST_ASSERT_FALSE(portunus_module_id_hash_input("PM", bytes, in, sizeof in));
}

/* MID-04: the ID fits every buffer the firmware copies it into (the
 * nanopb module_id fields are max_size:33). */
void test_fits_proto_field(void)
{
    TEST_ASSERT_TRUE(PORTUNUS_MODULE_ID_LEN <= 33);
}

int main(void)
{
    UNITY_BEGIN();
    g_count = load_vectors(g_vectors, 32);
    RUN_TEST(test_hash_input_matches_vectors);
    RUN_TEST(test_id_matches_vectors);
    RUN_TEST(test_rejects_bad_arguments);
    RUN_TEST(test_fits_proto_field);
    return UNITY_END();
}
