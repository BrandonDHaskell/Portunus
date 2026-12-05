# Portunus Access Module — Root CMakeLists.txt
#
# ESP-IDF project layout:
#   components/    Auto-scanned by ESP-IDF (shared types, config, interfaces, proto)
#   drivers/       EXTRA_COMPONENT_DIRS — hardware drivers implementing Portunus interfaces
#   services/      EXTRA_COMPONENT_DIRS — infrastructure services (event bus, WiFi, comms)
#   core/          EXTRA_COMPONENT_DIRS — system FSM orchestrator
#   main/          ESP-IDF special component (app entry / composition root)
#
# Adding a new driver or service: create a directory under the appropriate
# group with a CMakeLists.txt — it will be auto-discovered.  No edits here.

cmake_minimum_required(VERSION 3.16)

set(EXTRA_COMPONENT_DIRS
    ${CMAKE_CURRENT_LIST_DIR}/drivers
    ${CMAKE_CURRENT_LIST_DIR}/services
    ${CMAKE_CURRENT_LIST_DIR}/core
)

# The firmware version every heartbeat reports, and the app descriptor
# carries: the base version and the commit it was built from ("-dirty" for
# uncommitted changes), so the server can tell which image a door runs
# (audit FW-SEC-02). At most 23 characters: HeartbeatRequest.firmware_version
# is max_size:24. A build outside git reports the base version alone.
set(PORTUNUS_BASE_VERSION "0.1.0")
execute_process(
    COMMAND git describe --always --dirty --abbrev=8 --exclude=*
    WORKING_DIRECTORY ${CMAKE_CURRENT_LIST_DIR}
    OUTPUT_VARIABLE PORTUNUS_GIT_REV
    OUTPUT_STRIP_TRAILING_WHITESPACE
    ERROR_QUIET
    RESULT_VARIABLE PORTUNUS_GIT_RESULT)
if(PORTUNUS_GIT_RESULT EQUAL 0 AND PORTUNUS_GIT_REV)
    set(PROJECT_VER "${PORTUNUS_BASE_VERSION}-${PORTUNUS_GIT_REV}")
else()
    set(PROJECT_VER "${PORTUNUS_BASE_VERSION}")
endif()
string(SUBSTRING "${PROJECT_VER}" 0 23 PROJECT_VER)

include($ENV{IDF_PATH}/tools/cmake/project.cmake)

project(portunus_access_module)
