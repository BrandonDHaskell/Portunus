/* Clipping for IDisplay calls, kept free of ESP-IDF for the unit tier. */
#pragma once

#include <stdint.h>

/** Clip a w x h rectangle at (x, y) to a screen of sw x sh. Shrinks w and h
 *  in place; false if nothing of it is on screen. */
inline bool display_clip(uint16_t x, uint16_t y, uint16_t &w, uint16_t &h,
                         uint16_t sw, uint16_t sh)
{
    if (x >= sw || y >= sh || w == 0 || h == 0) {
        return false;
    }
    if (w > sw - x) {
        w = static_cast<uint16_t>(sw - x);
    }
    if (h > sh - y) {
        h = static_cast<uint16_t>(sh - y);
    }
    return true;
}

/** RGB565 in host order to the big-endian order the panel reads. */
inline uint16_t display_swap565(uint16_t c)
{
    return static_cast<uint16_t>((c >> 8) | (c << 8));
}
