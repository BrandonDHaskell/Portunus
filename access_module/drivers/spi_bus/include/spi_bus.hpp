/**
 * @file spi_bus.hpp
 * @brief The one SPI bus the MFRC522, the PEU screen and its touch panel share.
 *
 * Each driver adds its own device (chip select, clock, mode); the bus itself
 * is set up once here, by whichever driver initialises first. ESP-IDF's SPI
 * master arbitrates the bus between devices used from different tasks.
 */

#pragma once

#include "portunus_types.hpp"

/** Largest single transfer on the bus: one screen chunk of 2048 pixels. */
static constexpr int PORTUNUS_SPI_MAX_TRANSFER = 4096;

/**
 * @brief Initialise the shared bus on the pins from Kconfig. Idempotent.
 * @return PORTUNUS_OK once the bus is up, PORTUNUS_ERR_SPI_INIT otherwise.
 */
portunus_err_t portunus_spi_bus_init(void);
