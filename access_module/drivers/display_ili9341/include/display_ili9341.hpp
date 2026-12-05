/**
 * @file display_ili9341.hpp
 * @brief ILI9341 320x240 SPI screen implementing IDisplay (PEU door picker).
 *
 * Write-only: the panel's SDO stays unconnected (see Kconfig), so nothing is
 * read back. Shares the MFRC522's SPI bus (drivers/spi_bus) and holds it for
 * each drawing call, so a rectangle is never interleaved with a card read.
 * Pins and orientation come from Kconfig (CONFIG_PORTUNUS_LCD_*).
 */

#pragma once

#include "i_display.hpp"

#include "driver/spi_master.h"

#include <stddef.h>

class DisplayIli9341 : public IDisplay {
public:
    static constexpr uint16_t kWidth  = 320;
    static constexpr uint16_t kHeight = 240;

    portunus_err_t init() override;
    uint16_t width() const override { return kWidth; }
    uint16_t height() const override { return kHeight; }
    portunus_err_t fill_rect(uint16_t x, uint16_t y, uint16_t w, uint16_t h,
                             uint16_t rgb565) override;
    portunus_err_t blit(uint16_t x, uint16_t y, uint16_t w, uint16_t h,
                        const uint16_t *rgb565) override;
    void set_power(bool on) override;

private:
    spi_device_handle_t m_dev   = nullptr;
    bool                m_ready = false;
    bool                m_on    = false;

    portunus_err_t send(bool is_data, const void *buf, size_t len);
    portunus_err_t command(uint8_t cmd, const uint8_t *data = nullptr, size_t len = 0);
    portunus_err_t window(uint16_t x, uint16_t y, uint16_t w, uint16_t h);
};
