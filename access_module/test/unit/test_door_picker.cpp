/* Host unit tier: the PEU door picker's model, its screen, and the door list
 * slot (audit Q12). The picker decides which doors a new card gets, so the
 * mask must hold exactly the rows the sponsor ticked. */

#include "unity.h"

#include "door_list.hpp"
#include "door_picker.hpp"
#include "peu_screen.hpp"

#include <string.h>

#include <string>
#include <vector>

namespace L = picker_layout;

void setUp(void) { door_list_clear(); }
void tearDown(void) {}

/* Centre of visible row r, and of button b. */
static uint16_t row_y(uint8_t r) { return static_cast<uint16_t>(L::kHeaderH + r * L::kRowH + L::kRowH / 2); }
static uint16_t button_x(picker_button_t b) {
    return static_cast<uint16_t>(static_cast<int>(b) * L::kButtonW + L::kButtonW / 2);
}
static constexpr uint16_t kButtonY = L::kButtonsY + L::kButtonH / 2;

static picker_action_t press(DoorPicker &p, picker_button_t b) { return p.tap(button_x(b), kButtonY); }

/* ── DoorPicker ───────────────────────────────────────────────────────────── */

void test_rows_toggle_their_door(void) {
    DoorPicker p;
    p.reset(3);
    TEST_ASSERT_EQUAL_UINT32(0, p.mask());
    TEST_ASSERT_EQUAL(picker_action_t::TOGGLED, p.tap(100, row_y(0)));
    TEST_ASSERT_EQUAL(picker_action_t::TOGGLED, p.tap(5, row_y(2)));
    TEST_ASSERT_EQUAL_UINT32(0x5, p.mask());
    TEST_ASSERT_TRUE(p.ticked(0));
    TEST_ASSERT_FALSE(p.ticked(1));
    TEST_ASSERT_EQUAL(picker_action_t::TOGGLED, p.tap(300, row_y(0)));   /* untick */
    TEST_ASSERT_EQUAL_UINT32(0x4, p.mask());
}

void test_empty_rows_and_header_do_nothing(void) {
    DoorPicker p;
    p.reset(2);
    TEST_ASSERT_EQUAL(picker_action_t::NONE, p.tap(100, row_y(2)));   /* no third door */
    TEST_ASSERT_EQUAL(picker_action_t::NONE, p.tap(100, 5));          /* header */
    TEST_ASSERT_EQUAL(picker_action_t::NONE, p.tap(L::kWidth, row_y(0)));
    TEST_ASSERT_EQUAL(picker_action_t::NONE, p.tap(100, L::kHeight));
    TEST_ASSERT_EQUAL_UINT32(0, p.mask());
}

void test_next_needs_a_tick(void) {
    DoorPicker p;
    p.reset(1);
    TEST_ASSERT_FALSE(p.button_enabled(picker_button_t::NEXT));
    TEST_ASSERT_EQUAL(picker_action_t::NONE, press(p, picker_button_t::NEXT));
    (void)p.tap(100, row_y(0));
    TEST_ASSERT_TRUE(p.button_enabled(picker_button_t::NEXT));
    TEST_ASSERT_EQUAL(picker_action_t::NEXT, press(p, picker_button_t::NEXT));
    TEST_ASSERT_EQUAL(picker_action_t::CANCEL, press(p, picker_button_t::CANCEL));
}

/* Rows on later pages are later doors: ticking row 0 of page 2 sets the bit
 * for door 10, and paging keeps the ticks. */
void test_pages_map_rows_to_doors(void) {
    DoorPicker p;
    p.reset(12);
    TEST_ASSERT_EQUAL_UINT8(3, p.pages());
    TEST_ASSERT_FALSE(p.button_enabled(picker_button_t::UP));
    TEST_ASSERT_EQUAL(picker_action_t::NONE, press(p, picker_button_t::UP));
    (void)p.tap(100, row_y(1));                                         /* door 1 */
    TEST_ASSERT_EQUAL(picker_action_t::PAGED, press(p, picker_button_t::DOWN));
    TEST_ASSERT_EQUAL(picker_action_t::PAGED, press(p, picker_button_t::DOWN));
    TEST_ASSERT_EQUAL_UINT8(2, p.page());
    TEST_ASSERT_FALSE(p.button_enabled(picker_button_t::DOWN));
    TEST_ASSERT_EQUAL(picker_action_t::NONE, press(p, picker_button_t::DOWN));
    TEST_ASSERT_EQUAL(10, p.door_at_row(0));
    TEST_ASSERT_EQUAL(11, p.door_at_row(1));
    TEST_ASSERT_EQUAL(-1, p.door_at_row(2));
    (void)p.tap(100, row_y(0));                                         /* door 10 */
    TEST_ASSERT_EQUAL(picker_action_t::PAGED, press(p, picker_button_t::UP));
    TEST_ASSERT_EQUAL_UINT32((1u << 1) | (1u << 10), p.mask());
}

/* All 32 doors can be ticked: the mask's top bit is door 31. */
void test_full_list_uses_every_bit(void) {
    DoorPicker p;
    p.reset(40);                                   /* clamped to 32 */
    TEST_ASSERT_EQUAL_UINT8(32, p.count());
    TEST_ASSERT_EQUAL_UINT8(7, p.pages());
    for (uint8_t page = 0; page < p.pages(); ++page) {
        for (uint8_t r = 0; r < L::kRows; ++r) {
            if (p.door_at_row(r) >= 0) (void)p.tap(100, row_y(r));
        }
        (void)press(p, picker_button_t::DOWN);
    }
    TEST_ASSERT_EQUAL_UINT32(0xFFFFFFFFu, p.mask());
}

void test_reset_clears_ticks_and_page(void) {
    DoorPicker p;
    p.reset(8);
    (void)p.tap(100, row_y(0));
    (void)press(p, picker_button_t::DOWN);
    p.reset(8);
    TEST_ASSERT_EQUAL_UINT32(0, p.mask());
    TEST_ASSERT_EQUAL_UINT8(0, p.page());
}

void test_tap_detector_one_tap_per_press(void) {
    TapDetector t;
    TEST_ASSERT_FALSE(t.feed(false));
    TEST_ASSERT_TRUE(t.feed(true));
    TEST_ASSERT_FALSE(t.feed(true));     /* held */
    TEST_ASSERT_FALSE(t.feed(true));
    TEST_ASSERT_FALSE(t.feed(false));
    TEST_ASSERT_TRUE(t.feed(true));      /* a new press */
}

/* ── door_list slot ───────────────────────────────────────────────────────── */

void test_door_list_handed_over_by_seq(void) {
    door_list_t in{};
    in.seq   = 7;
    in.count = 2;
    strcpy(in.names[0], "Front");
    strcpy(in.names[1], "Lab");
    in.digest[0] = 0xAB;
    door_list_put(in);

    door_list_t out{};
    TEST_ASSERT_FALSE(door_list_get(6, &out));    /* an older request's answer */
    TEST_ASSERT_EQUAL_UINT8(0, out.count);
    TEST_ASSERT_TRUE(door_list_get(7, &out));
    TEST_ASSERT_EQUAL_UINT8(2, out.count);
    TEST_ASSERT_EQUAL_STRING("Lab", out.names[1]);
    TEST_ASSERT_EQUAL_HEX8(0xAB, out.digest[0]);
    door_list_clear();
    TEST_ASSERT_FALSE(door_list_get(7, &out));
    TEST_ASSERT_FALSE(door_list_get(0, &out));    /* an empty slot answers nothing */
}

/* ── PeuScreen ────────────────────────────────────────────────────────────── */

/* Records what was drawn: rectangles and the text of each blitted glyph. */
class FakeDisplay : public IDisplay {
public:
    bool                  on     = false;
    int                   fills  = 0;
    int                   blits  = 0;
    std::vector<uint16_t> blit_x;

    portunus_err_t init() override { return PORTUNUS_OK; }
    uint16_t width() const override { return 320; }
    uint16_t height() const override { return 240; }
    portunus_err_t fill_rect(uint16_t, uint16_t, uint16_t, uint16_t, uint16_t) override {
        ++fills;
        return PORTUNUS_OK;
    }
    portunus_err_t blit(uint16_t x, uint16_t, uint16_t, uint16_t, const uint16_t *) override {
        ++blits;
        blit_x.push_back(x);
        return PORTUNUS_OK;
    }
    void set_power(bool v) override { on = v; }
};

void test_text_cells_count_utf8_once(void) {
    TEST_ASSERT_EQUAL_size_t(5, PeuScreen::text_cells("Front", 40));
    TEST_ASSERT_EQUAL_size_t(4, PeuScreen::text_cells("Caf\xc3\xa9", 40));   /* é is one cell */
    TEST_ASSERT_EQUAL_size_t(3, PeuScreen::text_cells("Front", 3));
    TEST_ASSERT_EQUAL_size_t(0, PeuScreen::text_cells(nullptr, 3));
}

void test_draw_text_one_blit_per_cell(void) {
    FakeDisplay d;
    const uint16_t w = PeuScreen::draw_text(d, 10, 20, "Caf\xc3\xa9", 40, 0xFFFF, 0, 1);
    TEST_ASSERT_EQUAL_UINT16(32, w);
    TEST_ASSERT_EQUAL_INT(4, d.blits);
    TEST_ASSERT_EQUAL_UINT16(10 + 24, d.blit_x.back());
    /* A 32-byte name of 32 characters fits its 32 cells; longer is cut. */
    FakeDisplay d2;
    const std::string name(40, 'x');
    TEST_ASSERT_EQUAL_UINT16(32 * 8, PeuScreen::draw_text(d2, 40, 0, name.c_str(), 32, 0xFFFF, 0, 1));
    TEST_ASSERT_EQUAL_INT(32, d2.blits);
    TEST_ASSERT_EQUAL_UINT16(0, PeuScreen::draw_text(d2, 0, 0, "x", 1, 0xFFFF, 0, 3)); /* bad scale */
}

/* Every message fits the screen: titles at scale 2 (20 cells), lines at
 * scale 1 (40 cells). */
void test_messages_fit(void) {
    for (int s = 0; s <= static_cast<int>(peu_screen_t::CANCELLED); ++s) {
        const peu_message_t m = PeuScreen::message(static_cast<peu_screen_t>(s));
        TEST_ASSERT_NOT_NULL(m.title);
        TEST_ASSERT_TRUE(strlen(m.title) > 0);
        TEST_ASSERT_LESS_OR_EQUAL_size_t(20, strlen(m.title));
        TEST_ASSERT_LESS_OR_EQUAL_size_t(40, strlen(m.line1));
        TEST_ASSERT_LESS_OR_EQUAL_size_t(40, strlen(m.line2));
    }
}

void test_screen_power_follows_calls(void) {
    FakeDisplay d;
    PeuScreen screen(&d);
    screen.show(peu_screen_t::ARMED);
    TEST_ASSERT_TRUE(d.on);
    TEST_ASSERT_GREATER_THAN_INT(0, d.blits);
    screen.off();
    TEST_ASSERT_FALSE(d.on);

    PeuScreen none(nullptr);       /* no display: every call is a no-op */
    none.show(peu_screen_t::DONE);
    none.off();
}

void test_picker_draws_names(void) {
    FakeDisplay d;
    PeuScreen   screen(&d);
    door_list_t list{};
    list.count = 2;
    strcpy(list.names[0], "Front");
    strcpy(list.names[1], "Lab");
    DoorPicker p;
    p.reset(list.count);
    screen.show_picker(p, list);
    TEST_ASSERT_TRUE(d.on);
    /* Glyphs: header (21 + "1/1" = 3) + names (5 + 3) + buttons (6+2+4+4). */
    TEST_ASSERT_EQUAL_INT(21 + 3 + 5 + 3 + 6 + 2 + 4 + 4, d.blits);
}

int main(void) {
    UNITY_BEGIN();
    RUN_TEST(test_rows_toggle_their_door);
    RUN_TEST(test_empty_rows_and_header_do_nothing);
    RUN_TEST(test_next_needs_a_tick);
    RUN_TEST(test_pages_map_rows_to_doors);
    RUN_TEST(test_full_list_uses_every_bit);
    RUN_TEST(test_reset_clears_ticks_and_page);
    RUN_TEST(test_tap_detector_one_tap_per_press);
    RUN_TEST(test_door_list_handed_over_by_seq);
    RUN_TEST(test_text_cells_count_utf8_once);
    RUN_TEST(test_draw_text_one_blit_per_cell);
    RUN_TEST(test_messages_fit);
    RUN_TEST(test_screen_power_follows_calls);
    RUN_TEST(test_picker_draws_names);
    return UNITY_END();
}
