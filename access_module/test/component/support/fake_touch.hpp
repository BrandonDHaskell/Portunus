#pragma once
#include "i_touch.hpp"
#include "error_codes.hpp"

/* Touch double. The component tier injects EVENT_TOUCH_TAP directly instead
 * of running the poll task, so read() never reports a press; init_result
 * exercises the "touch failed, no picker" path. */
class FakeTouch : public ITouch {
public:
    portunus_err_t init_result = PORTUNUS_OK;

    portunus_err_t init() override { return init_result; }
    bool read(touch_point_t *) override { return false; }
};
