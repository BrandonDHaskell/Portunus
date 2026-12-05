/**
 * @file i_display.hpp
 * @brief Abstract interface for a small colour screen (the PEU door picker).
 *
 * Deliberately low level: filled rectangles and pixel blocks. Text, layout
 * and the picker live above it (core/provisioning_fsm/peu_screen), so a
 * different panel only needs these few calls.
 *
 * Coordinates are in the display's configured orientation, origin top left.
 * Colours are RGB565 in host byte order; the driver converts for the panel.
 * Calls outside the screen are clipped, never an error.
 */

#pragma once

#include "portunus_types.hpp"

#include <stdint.h>

class IDisplay {
public:
    virtual ~IDisplay() = default;

    /** Initialise the panel and leave it blank with the backlight off. */
    virtual portunus_err_t init() = 0;

    virtual uint16_t width() const  = 0;
    virtual uint16_t height() const = 0;

    /** Fill a w x h rectangle at (x, y) with one colour. */
    virtual portunus_err_t fill_rect(uint16_t x, uint16_t y, uint16_t w, uint16_t h,
                                     uint16_t rgb565) = 0;

    /** Copy w x h pixels (row-major, w * h values) to (x, y). */
    virtual portunus_err_t blit(uint16_t x, uint16_t y, uint16_t w, uint16_t h,
                                const uint16_t *rgb565) = 0;

    /** Turn the panel and its backlight on or off (sleep saves power and
     *  the backlight's life). Contents are kept while off. */
    virtual void set_power(bool on) = 0;
};
