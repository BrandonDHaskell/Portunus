# drivers/touch_xpt2046: XPT2046 resistive touch implementing ITouch (PEU
# door picker). Compiled in every PEU build like display_ili9341; main.cpp
# constructs it only with CONFIG_PORTUNUS_ENABLE_DISPLAY.

if(CONFIG_PORTUNUS_MODULE_TYPE_PROVISIONING_CONSOLE)
    set(_srcs "src/touch_xpt2046.cpp")
else()
    set(_srcs "")
endif()

idf_component_register(
    SRCS ${_srcs}
    INCLUDE_DIRS "include"
    REQUIRES
        portunus_interfaces
        portunus_types
        driver
    PRIV_REQUIRES
        portunus_config
        spi_bus
        freertos
)
