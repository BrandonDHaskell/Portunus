/**
 * @file door_picker.hpp
 * @brief The PEU door picker's state and touch layout (audit Q12).
 *
 * Pure logic, no ESP-IDF: which doors are ticked, which page shows, and what
 * a tap at (x, y) means. peu_screen draws from the same layout constants, so
 * what is drawn and what is hit cannot drift apart.
 *
 * Layout (landscape, 320 x 240):
 *
 *   y   0 ┌──────────────────────────────────────┐
 *         │ Pick doors to hand on        1/3     │  header
 *   y  32 ├──────────────────────────────────────┤
 *         │ [x] Front door                       │  five rows,
 *         │ [ ] Workshop                         │  36 px each
 *         │ ...                                  │
 *   y 212 ├─────────┬─────────┬─────────┬────────┤
 *         │ Cancel  │   Up    │  Down   │  Next  │  buttons
 *   y 240 └─────────┴─────────┴─────────┴────────┘
 */

#pragma once

#include <stddef.h>
#include <stdint.h>

namespace picker_layout {
constexpr uint16_t kWidth    = 320;
constexpr uint16_t kHeight   = 240;
constexpr uint16_t kHeaderH  = 32;
constexpr uint16_t kRowH     = 36;
constexpr uint8_t  kRows     = 5;
constexpr uint16_t kButtonsY = kHeaderH + kRowH * kRows;   /* 212 */
constexpr uint16_t kButtonH  = kHeight - kButtonsY;        /* 28 */
constexpr uint8_t  kButtons  = 4;
constexpr uint16_t kButtonW  = kWidth / kButtons;          /* 80 */
static_assert(kButtonsY < kHeight, "rows leave no room for the buttons");
}  // namespace picker_layout

/** What a tap did. */
enum class picker_action_t : uint8_t {
    NONE,       /**< Missed everything, or a button that does nothing now */
    TOGGLED,    /**< A door was ticked or unticked */
    PAGED,      /**< Up or Down moved to another page */
    CANCEL,     /**< Cancel: abandon the enrollment */
    NEXT,       /**< Next with at least one door ticked */
};

/** The picker's buttons, left to right. */
enum class picker_button_t : uint8_t { CANCEL = 0, UP = 1, DOWN = 2, NEXT = 3 };

class DoorPicker {
public:
    /** Start over with count doors (clamped to 32), none ticked, page 0. */
    void reset(uint8_t count);

    /** Apply a tap in display coordinates. */
    picker_action_t tap(uint16_t x, uint16_t y);

    uint8_t  count() const { return m_count; }
    uint32_t mask() const { return m_mask; }
    uint8_t  page() const { return m_page; }
    uint8_t  pages() const;
    bool     ticked(uint8_t door) const;

    /** Door index shown on visible row r of the current page, or -1. */
    int door_at_row(uint8_t row) const;

    /** Whether a button does anything right now (drawn greyed when not). */
    bool button_enabled(picker_button_t b) const;

private:
    uint8_t  m_count = 0;
    uint8_t  m_page  = 0;
    uint32_t m_mask  = 0;
};

/**
 * Turns touch samples into taps: one tap when a press begins, then nothing
 * until the panel is released. The poll task feeds it every sample.
 */
class TapDetector {
public:
    /** @return true when this sample starts a new press (a tap at the
     *          sample's point). */
    bool feed(bool pressed);

private:
    bool m_down = false;
};
