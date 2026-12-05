/* Raw XPT2046 readings to screen points, kept free of ESP-IDF for the unit
 * tier. */
#pragma once

#include "i_touch.hpp"

#include <stdint.h>

struct touch_cal_t {
    int32_t  x_min, x_max;   /* raw X at the left and right edges (after swap) */
    int32_t  y_min, y_max;   /* raw Y at the top and bottom edges (after swap) */
    bool     swap_xy;        /* screen X comes from the controller's Y */
    bool     invert_x;
    bool     invert_y;
    uint16_t width, height;  /* the screen, in its orientation */
};

/** Scale one axis: raw at min maps to 0, at max to size - 1, clamped.
 *  max may be below min (a reversed axis). */
inline uint16_t touch_scale(int32_t raw, int32_t min, int32_t max, uint16_t size)
{
    if (size == 0 || min == max) {
        return 0;
    }
    int32_t pos = (raw - min) * (int32_t)(size - 1) / (max - min);
    if (pos < 0) {
        pos = 0;
    }
    if (pos > size - 1) {
        pos = size - 1;
    }
    return (uint16_t)pos;
}

/** The controller's X and Y readings as a screen point. */
inline touch_point_t touch_map(uint16_t raw_x, uint16_t raw_y, const touch_cal_t &cal)
{
    const uint16_t ax = cal.swap_xy ? raw_y : raw_x;
    const uint16_t ay = cal.swap_xy ? raw_x : raw_y;
    touch_point_t p;
    p.x = touch_scale(ax, cal.x_min, cal.x_max, cal.width);
    p.y = touch_scale(ay, cal.y_min, cal.y_max, cal.height);
    if (cal.invert_x && cal.width > 0) {
        p.x = (uint16_t)(cal.width - 1 - p.x);
    }
    if (cal.invert_y && cal.height > 0) {
        p.y = (uint16_t)(cal.height - 1 - p.y);
    }
    return p;
}

/** Middle of three readings: drops one outlier from a noisy panel. */
inline uint16_t touch_median3(uint16_t a, uint16_t b, uint16_t c)
{
    if (a > b) {
        const uint16_t t = a;
        a = b;
        b = t;
    }
    if (b > c) {
        b = c;
    }
    return a > b ? a : b;
}
