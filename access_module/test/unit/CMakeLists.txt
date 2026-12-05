cmake_minimum_required(VERSION 3.16)
project(portunus_access_module_host_tests C CXX)

set(CMAKE_C_STANDARD 17)
set(CMAKE_C_STANDARD_REQUIRED ON)
set(CMAKE_CXX_STANDARD 23)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
add_compile_options(-Wall -Wextra)
enable_testing()

include(FetchContent)
FetchContent_Declare(unity
    GIT_REPOSITORY https://github.com/ThrowTheSwitch/Unity.git
    GIT_TAG        v2.6.0)
FetchContent_MakeAvailable(unity)
# Unity enables its 64-bit assertions only when long or pointers are 64-bit,
# so on the 32-bit host-m32 preset TEST_ASSERT_EQUAL_INT64 would fail at run
# time. The device's time_t is 64-bit, so the tests need them everywhere.
target_compile_definitions(unity PUBLIC UNITY_SUPPORT_64)

# access_module root, two levels up from test/unit
set(AM ${CMAKE_CURRENT_LIST_DIR}/../..)

add_executable(test_credential_types
    test_credential_types.c
    ${AM}/components/portunus_types/src/credential_types.c)
target_include_directories(test_credential_types PRIVATE
    ${AM}/components/portunus_types/include)
target_link_libraries(test_credential_types PRIVATE unity)
add_test(NAME credential_types COMMAND test_credential_types)

add_executable(test_system_fsm_decide
    test_system_fsm_decide.cpp
    ${AM}/core/system_fsm/src/system_fsm_decide.cpp)
target_include_directories(test_system_fsm_decide PRIVATE
    ${AM}/core/system_fsm/include
    ${AM}/components/portunus_types/include
    ${AM}/components/portunus_interfaces/include)
target_link_libraries(test_system_fsm_decide PRIVATE unity)
add_test(NAME system_fsm_decide COMMAND test_system_fsm_decide)

add_executable(test_grpc_wire
    test_grpc_wire.cpp
    ${AM}/services/grpc_client/src/grpc_wire.cpp)
target_include_directories(test_grpc_wire PRIVATE
    ${AM}/services/grpc_client/include)
target_link_libraries(test_grpc_wire PRIVATE unity)
add_test(NAME grpc_wire COMMAND test_grpc_wire)

add_executable(test_module_id
    test_module_id.cpp
    ${AM}/components/portunus_nvs/src/module_id.cpp)
target_include_directories(test_module_id PRIVATE
    ${AM}/components/portunus_nvs/include)
target_compile_definitions(test_module_id PRIVATE
    PORTUNUS_MODULE_ID_VECTORS="${AM}/../proto/testdata/module_id_vectors.txt")
target_link_libraries(test_module_id PRIVATE unity)
add_test(NAME module_id COMMAND test_module_id)

add_executable(test_reader_health
    test_reader_health.cpp
    ${AM}/core/system_fsm/src/reader_health.cpp)
target_include_directories(test_reader_health PRIVATE
    ${AM}/core/system_fsm/include
    ${AM}/components/portunus_types/include)
target_link_libraries(test_reader_health PRIVATE unity)
add_test(NAME reader_health COMMAND test_reader_health)

add_executable(test_wifi_backoff
    test_wifi_backoff.cpp
    ${AM}/services/wifi_reconnect/src/wifi_backoff.cpp)
target_include_directories(test_wifi_backoff PRIVATE
    ${AM}/services/wifi_reconnect/include)
target_link_libraries(test_wifi_backoff PRIVATE unity)
add_test(NAME wifi_backoff COMMAND test_wifi_backoff)

add_executable(test_door_strike_levels test_door_strike_levels.cpp)
target_include_directories(test_door_strike_levels PRIVATE
    ${AM}/drivers/access_point_gpio/include)
target_link_libraries(test_door_strike_levels PRIVATE unity)
add_test(NAME door_strike_levels COMMAND test_door_strike_levels)

add_executable(test_led_pattern
    test_led_pattern.cpp
    ${AM}/drivers/feedback_led/src/led_pattern.cpp)
target_include_directories(test_led_pattern PRIVATE
    ${AM}/drivers/feedback_led/include
    ${AM}/components/portunus_interfaces/include
    ${AM}/components/portunus_types/include)
target_link_libraries(test_led_pattern PRIVATE unity)
add_test(NAME led_pattern COMMAND test_led_pattern)

add_executable(test_input_debounce
    test_input_debounce.cpp
    ${AM}/drivers/access_point_gpio/src/debounce.cpp)
target_include_directories(test_input_debounce PRIVATE
    ${AM}/drivers/access_point_gpio/include
    ${AM}/drivers/arm_button_gpio/include)
target_link_libraries(test_input_debounce PRIVATE unity)
add_test(NAME input_debounce COMMAND test_input_debounce)

add_executable(test_iso14443a
    test_iso14443a.cpp
    ${AM}/drivers/reader_mfrc522/src/iso14443a.cpp)
target_include_directories(test_iso14443a PRIVATE
    ${AM}/drivers/reader_mfrc522/include
    ${AM}/components/portunus_types/include)
target_link_libraries(test_iso14443a PRIVATE unity)
add_test(NAME iso14443a COMMAND test_iso14443a)

add_executable(test_event_bus_core
    test_event_bus_core.cpp
    ${AM}/services/event_bus/src/event_bus_core.cpp)
target_include_directories(test_event_bus_core PRIVATE
    ${AM}/services/event_bus/include
    ${AM}/components/portunus_types/include)
target_link_libraries(test_event_bus_core PRIVATE unity)
add_test(NAME event_bus_core COMMAND test_event_bus_core)

add_executable(test_access_protocol
    test_access_protocol.cpp
    ${AM}/services/server_comm/src/access_protocol.cpp)
target_include_directories(test_access_protocol PRIVATE
    ${AM}/services/server_comm/include
    ${AM}/components/portunus_types/include)
target_compile_definitions(test_access_protocol PRIVATE
    PORTUNUS_HMAC_VECTORS="${AM}/../proto/testdata/hmac_vectors.txt")
target_link_libraries(test_access_protocol PRIVATE unity)
add_test(NAME access_protocol COMMAND test_access_protocol)

add_executable(test_door_picker
    test_door_picker.cpp
    ${AM}/core/provisioning_fsm/src/door_picker.cpp
    ${AM}/core/provisioning_fsm/src/peu_screen.cpp
    ${AM}/core/provisioning_fsm/src/font8x16.cpp
    ${AM}/components/portunus_door_list/src/door_list.cpp)
target_include_directories(test_door_picker PRIVATE
    ${AM}/core/provisioning_fsm/include
    ${AM}/components/portunus_door_list/include
    ${AM}/components/portunus_interfaces/include
    ${AM}/components/portunus_types/include)
target_link_libraries(test_door_picker PRIVATE unity)
add_test(NAME door_picker COMMAND test_door_picker)

add_executable(test_touch_map test_touch_map.cpp)
target_include_directories(test_touch_map PRIVATE
    ${AM}/drivers/touch_xpt2046/include
    ${AM}/drivers/display_ili9341/include
    ${AM}/components/portunus_interfaces/include
    ${AM}/components/portunus_types/include)
target_link_libraries(test_touch_map PRIVATE unity)
add_test(NAME touch_map COMMAND test_touch_map)

# Confirms the host-m32 preset still has the ESP32-S3's data model.
add_executable(test_target_abi test_target_abi.c)
target_link_libraries(test_target_abi PRIVATE unity)
add_test(NAME target_abi COMMAND test_target_abi)

add_executable(test_queue_pressure
    test_queue_pressure.cpp
    ${AM}/components/portunus_types/src/queue_pressure.cpp)
target_include_directories(test_queue_pressure PRIVATE
    ${AM}/components/portunus_types/include)
target_link_libraries(test_queue_pressure PRIVATE unity)
add_test(NAME queue_pressure COMMAND test_queue_pressure)
