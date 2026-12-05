#include "spi_bus.hpp"

#include "error_codes.hpp"
#include "pin_config.hpp"

#include "driver/spi_master.h"
#include "esp_log.h"

#include <atomic>

static const char *TAG = "spi_bus";

/* Drivers initialise from app_main before their tasks start; the flag is
 * atomic only so a reader re-init on its poll task sees the result. */
static std::atomic<bool> s_ready{false};

portunus_err_t portunus_spi_bus_init(void)
{
    if (s_ready) {
        return PORTUNUS_OK;
    }
    spi_bus_config_t cfg = {};
    cfg.mosi_io_num     = PIN_SPI_MOSI;
    cfg.miso_io_num     = PIN_SPI_MISO;
    cfg.sclk_io_num     = PIN_SPI_SCLK;
    cfg.quadwp_io_num   = -1;
    cfg.quadhd_io_num   = -1;
    cfg.max_transfer_sz = PORTUNUS_SPI_MAX_TRANSFER;

    const esp_err_t ret = spi_bus_initialize(PORTUNUS_SPI_HOST, &cfg, SPI_DMA_CH_AUTO);
    if (ret != ESP_OK) {
        ESP_LOGE(TAG, "SPI bus init failed: %s", esp_err_to_name(ret));
        return PORTUNUS_ERR_SPI_INIT;
    }
    s_ready = true;
    return PORTUNUS_OK;
}
