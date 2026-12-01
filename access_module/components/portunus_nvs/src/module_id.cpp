#include "module_id.hpp"

bool portunus_format_module_id(const uint8_t mac[6], char *out, size_t out_cap)
{
    if (out == nullptr || out_cap == 0) {
        return false;
    }
    out[0] = '\0';
    if (mac == nullptr || out_cap < PORTUNUS_MODULE_ID_LEN) {
        return false;
    }

    static const char HEX[] = "0123456789abcdef";
    static const char PREFIX[] = PORTUNUS_MODULE_ID_PREFIX;
    size_t n = 0;
    for (size_t i = 0; i + 1 < sizeof(PREFIX); ++i) {
        out[n++] = PREFIX[i];
    }
    for (size_t i = 0; i < 6; ++i) {
        out[n++] = HEX[mac[i] >> 4];
        out[n++] = HEX[mac[i] & 0x0F];
    }
    out[n] = '\0';
    return true;
}
