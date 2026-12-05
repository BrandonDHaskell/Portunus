/* Host unit tier: XPT2046 readings to screen points, and the ILI9341
 * driver's clipping and byte order. A wrong mapping ticks the wrong door. */

#include "unity.h"

#include "display_clip.hpp"
#include "touch_map.hpp"

void setUp(void) {}
void tearDown(void) {}

static touch_cal_t cal(void) {
    touch_cal_t c = {};
    c.x_min = 300;
    c.x_max = 3800;
    c.y_min = 300;
    c.y_max = 3800;
    c.width  = 320;
    c.height = 240;
    return c;
}

void test_edges_map_to_screen_edges(void) {
    const touch_cal_t c = cal();
    touch_point_t p = touch_map(300, 300, c);
    TEST_ASSERT_EQUAL_UINT16(0, p.x);
    TEST_ASSERT_EQUAL_UINT16(0, p.y);
    p = touch_map(3800, 3800, c);
    TEST_ASSERT_EQUAL_UINT16(319, p.x);
    TEST_ASSERT_EQUAL_UINT16(239, p.y);
    p = touch_map(2050, 2050, c);                 /* the middle */
    TEST_ASSERT_UINT16_WITHIN(1, 159, p.x);
    TEST_ASSERT_UINT16_WITHIN(1, 119, p.y);
}

void test_outside_calibration_clamps(void) {
    const touch_cal_t c = cal();
    touch_point_t p = touch_map(0, 4095, c);
    TEST_ASSERT_EQUAL_UINT16(0, p.x);
    TEST_ASSERT_EQUAL_UINT16(239, p.y);
}

void test_swap_and_invert(void) {
    touch_cal_t c = cal();
    c.swap_xy = true;
    touch_point_t p = touch_map(300, 3800, c);   /* controller X low, Y high */
    TEST_ASSERT_EQUAL_UINT16(319, p.x);          /* screen X from controller Y */
    TEST_ASSERT_EQUAL_UINT16(0, p.y);
    c.invert_x = true;
    c.invert_y = true;
    p = touch_map(300, 3800, c);
    TEST_ASSERT_EQUAL_UINT16(0, p.x);
    TEST_ASSERT_EQUAL_UINT16(239, p.y);
}

/* A reversed range (min above max) is the same as an inverted axis. */
void test_reversed_range(void) {
    touch_cal_t c = cal();
    c.x_min = 3800;
    c.x_max = 300;
    TEST_ASSERT_EQUAL_UINT16(319, touch_map(300, 300, c).x);
    TEST_ASSERT_EQUAL_UINT16(0, touch_map(3800, 300, c).x);
    c.x_max = c.x_min;                             /* degenerate: never divides by zero */
    TEST_ASSERT_EQUAL_UINT16(0, touch_map(1000, 300, c).x);
}

void test_median3(void) {
    TEST_ASSERT_EQUAL_UINT16(2, touch_median3(1, 2, 3));
    TEST_ASSERT_EQUAL_UINT16(2, touch_median3(3, 2, 1));
    TEST_ASSERT_EQUAL_UINT16(2, touch_median3(2, 3, 1));
    TEST_ASSERT_EQUAL_UINT16(2, touch_median3(1, 3, 2));
    TEST_ASSERT_EQUAL_UINT16(5, touch_median3(5, 5, 4000));
    TEST_ASSERT_EQUAL_UINT16(7, touch_median3(0, 7, 7));
}

void test_clip(void) {
    uint16_t w = 50, h = 50;
    TEST_ASSERT_TRUE(display_clip(300, 220, w, h, 320, 240));
    TEST_ASSERT_EQUAL_UINT16(20, w);
    TEST_ASSERT_EQUAL_UINT16(20, h);
    w = 10;
    h = 10;
    TEST_ASSERT_FALSE(display_clip(320, 0, w, h, 320, 240));
    TEST_ASSERT_FALSE(display_clip(0, 240, w, h, 320, 240));
    w = 0;
    TEST_ASSERT_FALSE(display_clip(0, 0, w, h, 320, 240));
    w = 320;
    h = 240;
    TEST_ASSERT_TRUE(display_clip(0, 0, w, h, 320, 240));
    TEST_ASSERT_EQUAL_UINT16(320, w);
}

void test_swap565(void) {
    TEST_ASSERT_EQUAL_HEX16(0x00F8, display_swap565(0xF800));
    TEST_ASSERT_EQUAL_HEX16(0x1234, display_swap565(display_swap565(0x1234)));
}

int main(void) {
    UNITY_BEGIN();
    RUN_TEST(test_edges_map_to_screen_edges);
    RUN_TEST(test_outside_calibration_clamps);
    RUN_TEST(test_swap_and_invert);
    RUN_TEST(test_reversed_range);
    RUN_TEST(test_median3);
    RUN_TEST(test_clip);
    RUN_TEST(test_swap565);
    return UNITY_END();
}
