/* 8x16 bitmap font for the PEU screen: printable ASCII only. Each glyph is
 * 16 rows of one byte, most significant bit leftmost. */
#pragma once

#include <stdint.h>

static constexpr char    FONT8X16_FIRST  = 0x20;  /* space */
static constexpr char    FONT8X16_LAST   = 0x7E;  /* tilde */
static constexpr int     FONT8X16_GLYPHS = FONT8X16_LAST - FONT8X16_FIRST + 1;
static constexpr int     FONT8X16_WIDTH  = 8;
static constexpr int     FONT8X16_HEIGHT = 16;

extern const uint8_t kFont8x16[FONT8X16_GLYPHS][FONT8X16_HEIGHT];
