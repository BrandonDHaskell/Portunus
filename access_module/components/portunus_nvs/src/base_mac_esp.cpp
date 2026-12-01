#include "base_mac.hpp"

#include "esp_mac.h"

esp_err_t portunus_read_base_mac(uint8_t mac[6])
{
    /* The factory base MAC burned into eFuse BLK0: read-only, unique per
     * chip. This is the Wi-Fi station MAC esptool's read_mac reports. */
    return esp_efuse_mac_get_default(mac);
}
