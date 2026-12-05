#include "door_picker.hpp"

namespace L = picker_layout;

static constexpr uint8_t kMaxDoors = 32;   /* the bits of door_mask */

void DoorPicker::reset(uint8_t count)
{
    m_count = count > kMaxDoors ? kMaxDoors : count;
    m_page  = 0;
    m_mask  = 0;
}

uint8_t DoorPicker::pages() const
{
    if (m_count == 0) {
        return 1;
    }
    return static_cast<uint8_t>((m_count + L::kRows - 1) / L::kRows);
}

bool DoorPicker::ticked(uint8_t door) const
{
    return door < m_count && (m_mask & (UINT32_C(1) << door)) != 0;
}

int DoorPicker::door_at_row(uint8_t row) const
{
    if (row >= L::kRows) {
        return -1;
    }
    const int door = m_page * L::kRows + row;
    return door < m_count ? door : -1;
}

bool DoorPicker::button_enabled(picker_button_t b) const
{
    switch (b) {
    case picker_button_t::CANCEL: return true;
    case picker_button_t::UP:     return m_page > 0;
    case picker_button_t::DOWN:   return m_page + 1 < pages();
    case picker_button_t::NEXT:   return m_mask != 0;
    }
    return false;
}

picker_action_t DoorPicker::tap(uint16_t x, uint16_t y)
{
    if (x >= L::kWidth || y >= L::kHeight || y < L::kHeaderH) {
        return picker_action_t::NONE;
    }

    if (y < L::kButtonsY) {
        const int door = door_at_row(static_cast<uint8_t>((y - L::kHeaderH) / L::kRowH));
        if (door < 0) {
            return picker_action_t::NONE;
        }
        m_mask ^= UINT32_C(1) << door;
        return picker_action_t::TOGGLED;
    }

    const auto b = static_cast<picker_button_t>(x / L::kButtonW);
    if (!button_enabled(b)) {
        return picker_action_t::NONE;
    }
    switch (b) {
    case picker_button_t::CANCEL:
        return picker_action_t::CANCEL;
    case picker_button_t::UP:
        --m_page;
        return picker_action_t::PAGED;
    case picker_button_t::DOWN:
        ++m_page;
        return picker_action_t::PAGED;
    case picker_button_t::NEXT:
        return picker_action_t::NEXT;
    }
    return picker_action_t::NONE;
}

bool TapDetector::feed(bool pressed)
{
    const bool tap = pressed && !m_down;
    m_down = pressed;
    return tap;
}
