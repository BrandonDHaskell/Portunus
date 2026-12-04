/**
 * @file access_point_gpio.h
 * @brief IAccessPoint implementation using GPIO door strike and reed switch.
 *
 * Wraps GPIO-based door strike control and reed switch sensing behind
 * the standard IAccessPoint interface.  The door strike and reed switch
 * HAL code is internal to this component.
 *
 * Interface: IAccessPoint (portunus_interfaces)
 */

#pragma once

#include "i_access_point.hpp"

/**
 * @brief Concrete access point backed by GPIO door strike + reed switch.
 */
class AccessPointGpio : public IAccessPoint {
public:
    AccessPointGpio() = default;

    /**
     * @brief Drive the strike to its locked level now, before the rest of
     *        boot (NVS, Wi-Fi) runs, and hold it there across resets.
     *
     * Call first thing in app_main. Without it the pin is unconfigured
     * until the FSM starts, up to the Wi-Fi connect timeout, or for good
     * after an early halt (FW-HAL-01). init() later finds the strike
     * already set up. Without strike hardware in Kconfig it does nothing.
     */
    static portunus_err_t lockEarly();

    portunus_err_t init() override;
    portunus_err_t unlock() override;
    portunus_err_t lock() override;
    bool           is_open() override;
};
