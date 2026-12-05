/**
 * @file i_touch.hpp
 * @brief Abstract interface for a touch panel over the PEU screen.
 *
 * read() reports where the panel is pressed right now, already mapped to
 * the display's coordinates. Turning presses into taps (one per touch) is
 * the caller's job, so the driver stays a plain sampler.
 */

#pragma once

#include "portunus_types.hpp"

#include <stdint.h>

/** A point on the display, in its configured orientation. */
typedef struct {
    uint16_t x;
    uint16_t y;
} touch_point_t;

class ITouch {
public:
    virtual ~ITouch() = default;

    /** Initialise the touch controller. */
    virtual portunus_err_t init() = 0;

    /**
     * @brief Sample the panel. Must not block for long (a few SPI reads).
     * @param out  Receives the pressed point when the result is true.
     * @return true while the panel is pressed firmly enough to trust.
     */
    virtual bool read(touch_point_t *out) = 0;
};
