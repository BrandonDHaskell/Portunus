#include "door_list.hpp"

#include <mutex>

namespace {

std::mutex  s_lock;
door_list_t s_list{};
bool        s_full = false;

}  // namespace

void door_list_put(const door_list_t &list)
{
    const std::lock_guard<std::mutex> guard(s_lock);
    s_list = list;
    s_full = true;
}

bool door_list_get(uint32_t seq, door_list_t *out)
{
    if (out == nullptr) {
        return false;
    }
    const std::lock_guard<std::mutex> guard(s_lock);
    if (!s_full || s_list.seq != seq) {
        return false;
    }
    *out = s_list;
    return true;
}

void door_list_clear()
{
    const std::lock_guard<std::mutex> guard(s_lock);
    s_list = door_list_t{};
    s_full = false;
}
