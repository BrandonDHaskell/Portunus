# portunus_door_list: hands the sponsor's door list from server_comm to the
# PEU FSM (door picker). Plain C++ with std::mutex: no ESP-IDF dependency.
idf_component_register(
    SRCS "src/door_list.cpp"
    INCLUDE_DIRS "include"
)
