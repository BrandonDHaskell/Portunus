# portunus_types — Dependency-free shared type definitions
idf_component_register(
    SRCS
        "src/credential_types.c"
        "src/queue_pressure.cpp"
    INCLUDE_DIRS
        "include"
)

# The project's version (git commit, see the root CMakeLists.txt) for every
# component that reports it.
idf_build_get_property(portunus_project_ver PROJECT_VER)
if(portunus_project_ver)
    target_compile_definitions(${COMPONENT_LIB} INTERFACE PORTUNUS_FW_VERSION="${portunus_project_ver}")
endif()
