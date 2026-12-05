# drivers/display_ili9341: ILI9341 SPI screen implementing IDisplay (PEU
# door picker). Compiled in every PEU build, so the board compiles in CI
# cover it whether or not a board enables the screen; main.cpp constructs it
# only with CONFIG_PORTUNUS_ENABLE_DISPLAY.

if(CONFIG_PORTUNUS_MODULE_TYPE_PROVISIONING_CONSOLE)
    set(_srcs "src/display_ili9341.cpp")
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
