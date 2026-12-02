# components/portunus_nvs — runtime device configuration
#
# Reads deployment secrets (HMAC key, WiFi credentials) and site-specific
# values (server host/port) from the "portunus" NVS namespace at boot, and
# derives the module ID from the firmware variant and the chip's factory
# base MAC (module_id.hpp).
#
# Consumers (wifi_mgr, server_comm) depend on this component and receive
# a populated portunus_device_config_t via their init functions.

set(srcs "src/portunus_nvs.cpp" "src/module_id.cpp")
set(priv_requires mbedtls)
if(IDF_TARGET STREQUAL "linux")
    # No eFuse on the host: a fixed test MAC (see base_mac_linux.cpp).
    list(APPEND srcs "src/base_mac_linux.cpp")
else()
    list(APPEND srcs "src/base_mac_esp.cpp")
    list(APPEND priv_requires esp_hw_support)
endif()

idf_component_register(
    SRCS
        ${srcs}
    INCLUDE_DIRS
        "include"
    REQUIRES
        nvs_flash
    PRIV_REQUIRES
        ${priv_requires}
)
