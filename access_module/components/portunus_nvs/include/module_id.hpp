/**
 * @file module_id.hpp
 * @brief The module ID: derived from the module's function and its chip,
 *        never configured.
 *
 * Every module identifies itself to the server as a type prefix, "ac" (an
 * access control unit) or "pm" (a PEU), a hyphen, and the first twelve
 * lowercase hex digits of SHA-256("{prefix}|{mac_hex}"), where mac_hex is
 * the chip's factory base MAC (eFuse) as twelve lowercase hex digits, e.g.
 * "ac-6d0f1c73aba8". The prefix comes from the firmware variant chosen at
 * build time, so the server can tell what a module does from its ID alone.
 *
 * The ID survives reflashing with the same variant and changes when the
 * variant (the board's function) or the hardware changes; the server's
 * permanent module records rely on this. proto/testdata/module_id_vectors.txt
 * holds the golden vectors both sides test against.
 *
 * Pure: no ESP-IDF dependency and no hashing here, so the host unit tier tests
 * it directly. The caller computes SHA-256 over the hash input.
 */
#pragma once

#include <stddef.h>
#include <stdint.h>

#define PORTUNUS_MODULE_ID_PREFIX_ACCESS "ac"
#define PORTUNUS_MODULE_ID_PREFIX_PEU    "pm"

/** Prefix (2) + "-" + 12 hex digits + NUL. */
#define PORTUNUS_MODULE_ID_LEN         16
/** Prefix (2) + "|" + 12 hex digits of the MAC + NUL. */
#define PORTUNUS_MODULE_ID_INPUT_LEN   16
#define PORTUNUS_MODULE_ID_DIGEST_LEN  32

/**
 * @brief Write the SHA-256 input "{prefix}|{mac_hex}" into @p out.
 * @return false, leaving @p out empty when @p out_cap > 0, if @p prefix is
 *         not one of the two prefixes, @p mac or @p out is null, or
 *         @p out_cap < PORTUNUS_MODULE_ID_INPUT_LEN.
 */
bool portunus_module_id_hash_input(const char *prefix, const uint8_t mac[6],
                                   char *out, size_t out_cap);

/**
 * @brief Format "{prefix}-" plus the first 12 hex digits of @p digest.
 * @param digest SHA-256 of the hash input (PORTUNUS_MODULE_ID_DIGEST_LEN bytes).
 * @return false, leaving @p out empty when @p out_cap > 0, on the same
 *         conditions as portunus_module_id_hash_input (with @p digest for
 *         @p mac and PORTUNUS_MODULE_ID_LEN for the capacity).
 */
bool portunus_format_module_id(const char *prefix, const uint8_t *digest,
                               char *out, size_t out_cap);
