#pragma once

#include <stdint.h>
#include "esp_err.h"

/** Read the chip's factory base MAC (per-target implementation). */
esp_err_t portunus_read_base_mac(uint8_t mac[6]);
