#pragma once
#include "i_display.hpp"
#include "error_codes.hpp"

/* Screen double: records power and counts drawing calls. init_result
 * exercises the "screen failed, LED only, no picker" path. */
class FakeDisplay : public IDisplay {
public:
    portunus_err_t init_result = PORTUNUS_OK;
    bool           on          = false;
    int            draws       = 0;   /* fill_rect + blit calls */

    portunus_err_t init() override { return init_result; }
    uint16_t width() const override { return 320; }
    uint16_t height() const override { return 240; }
    portunus_err_t fill_rect(uint16_t, uint16_t, uint16_t, uint16_t, uint16_t) override {
        ++draws;
        return PORTUNUS_OK;
    }
    portunus_err_t blit(uint16_t, uint16_t, uint16_t, uint16_t, const uint16_t *) override {
        ++draws;
        return PORTUNUS_OK;
    }
    void set_power(bool v) override { on = v; }
};
