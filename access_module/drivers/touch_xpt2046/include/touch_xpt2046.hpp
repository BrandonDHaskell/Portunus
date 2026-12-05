/**
 * @file touch_xpt2046.hpp
 * @brief XPT2046 resistive touch controller implementing ITouch.
 *
 * On the shared SPI bus (drivers/spi_bus) at 1 MHz (the chip allows 2.5).
 * T_IRQ is checked first, so an untouched panel costs no bus time. Pins and
 * calibration come from Kconfig (CONFIG_PORTUNUS_TOUCH_*).
 */

#pragma once

#include "i_touch.hpp"

#include "driver/spi_master.h"

class TouchXpt2046 : public ITouch {
public:
    /** @param width, height  The screen the readings map onto. */
    TouchXpt2046(uint16_t width, uint16_t height) : m_width(width), m_height(height) {}

    portunus_err_t init() override;
    bool read(touch_point_t *out) override;

private:
    uint16_t            m_width;
    uint16_t            m_height;
    spi_device_handle_t m_dev = nullptr;

    bool sample(uint8_t cmd, uint16_t *out);
};
