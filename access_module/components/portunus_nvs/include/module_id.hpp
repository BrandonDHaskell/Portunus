/**
 * @file module_id.hpp
 * @brief The module ID: derived from the chip, never configured.
 *
 * Every module identifies itself to the server as "pm-" followed by the
 * twelve lowercase hex digits of the chip's factory base MAC (eFuse), e.g.
 * "pm-dcb4d9142518". The ID is unique per chip, survives reflashing, cannot
 * be mistyped, and changes when the hardware is replaced, which is what the
 * server's permanent module records rely on: a revoked chip stays revoked,
 * and replacement hardware is commissioned as a new module.
 *
 * Pure: no ESP-IDF dependency, so the host unit tier tests it directly.
 */

#pragma once

#include <stddef.h>
#include <stdint.h>

#define PORTUNUS_MODULE_ID_PREFIX "pm-"
/** "pm-" + 12 hex digits + NUL. */
#define PORTUNUS_MODULE_ID_LEN    16

/**
 * @brief Format a base MAC as a module ID.
 * @return false, leaving @p out empty when @p out_cap > 0, if @p mac or
 *         @p out is null or @p out_cap < PORTUNUS_MODULE_ID_LEN.
 */
bool portunus_format_module_id(const uint8_t mac[6], char *out, size_t out_cap);
