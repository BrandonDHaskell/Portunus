/**
 * @file peu_screen.hpp
 * @brief What the PEU screen shows: one message per step, and the door picker.
 *
 * Draws through IDisplay only (no ESP-IDF), so the host tiers can check it
 * against a fake display. The FSM task is the only caller.
 */

#pragma once

#include "door_list.hpp"
#include "door_picker.hpp"
#include "i_display.hpp"

#include <stddef.h>
#include <stdint.h>

/** The PEU's full-screen messages, one per step or result. */
enum class peu_screen_t : uint8_t {
    IDLE,
    ARMED,
    LOADING,
    NEW_CARD,
    CONFIRM,
    SENDING,
    DONE,
    PENDING,
    DUPLICATE,
    REFUSED,
    NOT_SPONSOR,
    NOT_SET_UP,
    NO_DOORS,
    DOORS_CHANGED,
    SERVER_ERROR,
    CANCELLED,
};

/** RGB565 colours the screen uses. */
namespace peu_color {
constexpr uint16_t kBlack    = 0x0000;
constexpr uint16_t kWhite    = 0xFFFF;
constexpr uint16_t kGreen    = 0x07E0;
constexpr uint16_t kRed      = 0xF800;
constexpr uint16_t kAmber    = 0xFD20;
constexpr uint16_t kBlue     = 0x041F;
constexpr uint16_t kNavy     = 0x0010;
constexpr uint16_t kGrey     = 0x8410;
constexpr uint16_t kDarkGrey = 0x2104;
}  // namespace peu_color

/** Title, two lines and the title's colour for a message. */
struct peu_message_t {
    const char *title;
    const char *line1;
    const char *line2;
    uint16_t    color;
};

class PeuScreen {
public:
    explicit PeuScreen(IDisplay *display) : m_display(display) {}

    /** Panel and backlight off (Sleep). */
    void off();

    /** Panel on, showing message s. */
    void show(peu_screen_t s);

    /** Panel on, showing the picker's current page of list. */
    void show_picker(const DoorPicker &picker, const door_list_t &list);

    /** The text show() draws for s (for tests and logs). */
    static peu_message_t message(peu_screen_t s);

    /** Characters text occupies on screen: each UTF-8 sequence counts once
     *  (drawn as '?' when not printable ASCII), at most max_chars. */
    static size_t text_cells(const char *text, size_t max_chars);

    /** Draw text at (x, y), each cell 8 x 16 pixels times scale, at most
     *  max_chars cells. Returns the width drawn. */
    static uint16_t draw_text(IDisplay &d, uint16_t x, uint16_t y, const char *text,
                              size_t max_chars, uint16_t fg, uint16_t bg, uint8_t scale);

private:
    IDisplay *m_display;

    void centered(uint16_t y, const char *text, uint16_t fg, uint8_t scale);
};
