#include "base_mac.hpp"

#include <string.h>

esp_err_t portunus_read_base_mac(uint8_t mac[6])
{
    /* The IDF linux target has no eFuse. A fixed, locally administered
     * (0x02) address gives the host test tiers a stable module ID that no
     * real chip can have. */
    static const uint8_t TEST_MAC[6] = {0x02, 0x00, 0x00, 0x00, 0x00, 0x01};
    memcpy(mac, TEST_MAC, sizeof(TEST_MAC));
    return ESP_OK;
}
