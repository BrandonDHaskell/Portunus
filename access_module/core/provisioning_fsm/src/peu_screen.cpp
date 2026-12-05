#include "peu_screen.hpp"

#include "font8x16.hpp"

#include <stdio.h>

namespace L = picker_layout;
namespace C = peu_color;

/* The largest glyph cell drawn (scale 2): 16 x 32 pixels. */
static constexpr uint8_t kMaxScale = 2;

/* Name column: after the checkbox, 32 cells fit before the right edge. */
static constexpr uint16_t kNameX     = 40;
static constexpr size_t   kNameCells = 32;

peu_message_t PeuScreen::message(peu_screen_t s)
{
    switch (s) {
    case peu_screen_t::IDLE:          return {"Portunus", "Press the button", "to enroll a card", C::kBlue};
    case peu_screen_t::ARMED:         return {"Sponsor", "Scan your card", "", C::kBlue};
    case peu_screen_t::LOADING:       return {"One moment", "Getting your doors", "", C::kBlue};
    case peu_screen_t::NEW_CARD:      return {"New card", "Scan the new card", "", C::kBlue};
    case peu_screen_t::CONFIRM:       return {"Confirm", "Sponsor: scan your", "card again to send", C::kAmber};
    case peu_screen_t::SENDING:       return {"Sending", "", "", C::kBlue};
    case peu_screen_t::DONE:          return {"Done", "The card can now open", "the doors handed on", C::kGreen};
    case peu_screen_t::PENDING:       return {"Pending", "An account must", "approve this card", C::kAmber};
    case peu_screen_t::DUPLICATE:     return {"Already known", "This card is", "already enrolled", C::kAmber};
    case peu_screen_t::REFUSED:       return {"Refused", "The server refused", "this enrollment", C::kRed};
    case peu_screen_t::NOT_SPONSOR:   return {"Not a sponsor", "This card cannot", "sponsor new cards", C::kRed};
    case peu_screen_t::NOT_SET_UP:    return {"Not set up", "This console is not", "commissioned as a PEU", C::kRed};
    case peu_screen_t::NO_DOORS:      return {"No doors", "You hold no doors", "to hand on", C::kRed};
    case peu_screen_t::DOORS_CHANGED: return {"Doors changed", "Your doors changed.", "Please start again.", C::kAmber};
    case peu_screen_t::SERVER_ERROR:       return {"Error", "Could not reach", "the server", C::kRed};
    case peu_screen_t::CANCELLED:     return {"Cancelled", "Nothing was sent", "", C::kAmber};
    }
    return {"", "", "", C::kWhite};
}

size_t PeuScreen::text_cells(const char *text, size_t max_chars)
{
    size_t cells = 0;
    for (const char *p = text; p != nullptr && *p != '\0' && cells < max_chars; ++p) {
        const auto c = static_cast<unsigned char>(*p);
        if ((c & 0xC0) != 0x80) {   /* a UTF-8 continuation byte adds no cell */
            ++cells;
        }
    }
    return cells;
}

uint16_t PeuScreen::draw_text(IDisplay &d, uint16_t x, uint16_t y, const char *text,
                              size_t max_chars, uint16_t fg, uint16_t bg, uint8_t scale)
{
    if (text == nullptr || scale == 0 || scale > kMaxScale) {
        return 0;
    }
    const uint16_t cw = FONT8X16_WIDTH * scale;
    const uint16_t ch = FONT8X16_HEIGHT * scale;
    static uint16_t cell[FONT8X16_WIDTH * kMaxScale * FONT8X16_HEIGHT * kMaxScale];

    size_t   cells = 0;
    uint16_t cx    = x;
    for (const char *p = text; *p != '\0' && cells < max_chars; ++p) {
        auto c = static_cast<unsigned char>(*p);
        if ((c & 0xC0) == 0x80) {
            continue;                 /* rest of a multi-byte character */
        }
        if (c < FONT8X16_FIRST || c > FONT8X16_LAST) {
            c = '?';
        }
        const uint8_t *glyph = kFont8x16[c - FONT8X16_FIRST];
        for (uint16_t row = 0; row < ch; ++row) {
            const uint8_t bits = glyph[row / scale];
            for (uint16_t col = 0; col < cw; ++col) {
                const bool on = (bits & (0x80U >> (col / scale))) != 0;
                cell[row * cw + col] = on ? fg : bg;
            }
        }
        (void)d.blit(cx, y, cw, ch, cell);
        cx = static_cast<uint16_t>(cx + cw);
        ++cells;
    }
    return static_cast<uint16_t>(cx - x);
}

void PeuScreen::centered(uint16_t y, const char *text, uint16_t fg, uint8_t scale)
{
    const size_t   max   = m_display->width() / (FONT8X16_WIDTH * scale);
    const size_t   cells = text_cells(text, max);
    const uint16_t w     = static_cast<uint16_t>(cells * FONT8X16_WIDTH * scale);
    const uint16_t x     = w < m_display->width() ? (m_display->width() - w) / 2 : 0;
    (void)draw_text(*m_display, x, y, text, max, fg, C::kBlack, scale);
}

void PeuScreen::off()
{
    if (m_display != nullptr) {
        m_display->set_power(false);
    }
}

void PeuScreen::show(peu_screen_t s)
{
    if (m_display == nullptr) {
        return;
    }
    const peu_message_t m = message(s);
    m_display->set_power(true);
    (void)m_display->fill_rect(0, 0, m_display->width(), m_display->height(), C::kBlack);
    (void)m_display->fill_rect(0, 0, m_display->width(), 6, m.color);
    centered(64, m.title, m.color, 2);
    centered(128, m.line1, C::kWhite, 1);
    centered(152, m.line2, C::kWhite, 1);
}

void PeuScreen::show_picker(const DoorPicker &picker, const door_list_t &list)
{
    if (m_display == nullptr) {
        return;
    }
    IDisplay &d = *m_display;
    d.set_power(true);

    /* Header: what to do, and which page. */
    (void)d.fill_rect(0, 0, L::kWidth, L::kHeaderH, C::kNavy);
    (void)draw_text(d, 8, 8, "Pick doors to hand on", 24, C::kWhite, C::kNavy, 1);
    char pages[12];
    (void)snprintf(pages, sizeof pages, "%u/%u%s", (unsigned)(picker.page() + 1),
                   (unsigned)picker.pages(), list.truncated ? "+" : "");
    const uint16_t pw = static_cast<uint16_t>(text_cells(pages, sizeof pages) * FONT8X16_WIDTH);
    (void)draw_text(d, static_cast<uint16_t>(L::kWidth - 8 - pw), 8, pages, sizeof pages,
                    C::kWhite, C::kNavy, 1);

    /* Rows: a checkbox and the door's name. */
    for (uint8_t r = 0; r < L::kRows; ++r) {
        const auto     y    = static_cast<uint16_t>(L::kHeaderH + r * L::kRowH);
        const uint16_t bg   = (r % 2 == 0) ? C::kBlack : C::kDarkGrey;
        const int      door = picker.door_at_row(r);
        (void)d.fill_rect(0, y, L::kWidth, L::kRowH, bg);
        if (door < 0) {
            continue;
        }
        const auto box_y = static_cast<uint16_t>(y + (L::kRowH - 20) / 2);
        (void)d.fill_rect(8, box_y, 20, 20, C::kWhite);
        (void)d.fill_rect(10, static_cast<uint16_t>(box_y + 2), 16, 16, bg);
        if (picker.ticked(static_cast<uint8_t>(door))) {
            (void)d.fill_rect(12, static_cast<uint16_t>(box_y + 4), 12, 12, C::kGreen);
        }
        const char *name = door < list.count ? list.names[door] : "";
        (void)draw_text(d, kNameX, static_cast<uint16_t>(y + (L::kRowH - 16) / 2), name,
                        kNameCells, C::kWhite, bg, 1);
    }

    /* Buttons, greyed when they would do nothing. */
    static const char *const kLabels[L::kButtons] = {"Cancel", "Up", "Down", "Next"};
    static const uint16_t    kColors[L::kButtons] = {C::kRed, C::kBlue, C::kBlue, C::kGreen};
    for (uint8_t b = 0; b < L::kButtons; ++b) {
        const auto     x     = static_cast<uint16_t>(b * L::kButtonW);
        const bool     on    = picker.button_enabled(static_cast<picker_button_t>(b));
        const uint16_t color = on ? kColors[b] : C::kDarkGrey;
        (void)d.fill_rect(x, L::kButtonsY, L::kButtonW, L::kButtonH, C::kBlack);
        (void)d.fill_rect(static_cast<uint16_t>(x + 1), static_cast<uint16_t>(L::kButtonsY + 1),
                          L::kButtonW - 2, L::kButtonH - 2, color);
        const auto lw = static_cast<uint16_t>(text_cells(kLabels[b], 8) * FONT8X16_WIDTH);
        (void)draw_text(d, static_cast<uint16_t>(x + (L::kButtonW - lw) / 2),
                        static_cast<uint16_t>(L::kButtonsY + (L::kButtonH - 16) / 2), kLabels[b], 8,
                        on ? C::kWhite : C::kGrey, color, 1);
    }
}
