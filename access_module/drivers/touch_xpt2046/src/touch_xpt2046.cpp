#include "touch_xpt2046.hpp"

#include "error_codes.hpp"
#include "pin_config.hpp"
#include "spi_bus.hpp"
#include "touch_map.hpp"

#include "driver/gpio.h"
#include "esp_log.h"
#include "freertos/FreeRTOS.h"

static const char *TAG = "xpt2046";

/* Control bytes: start bit, channel, 12-bit differential, power-down
 * between conversions with PENIRQ enabled (PD1:0 = 00). */
enum : uint8_t {
    CMD_X  = 0xD0,
    CMD_Y  = 0x90,
    CMD_Z1 = 0xB0,
    CMD_Z2 = 0xC0,
};

/* Below this pressure a reading is a brushing touch or noise. */
static constexpr int32_t kMinPressure = 400;

static constexpr int kSpiHz = 1000 * 1000;

portunus_err_t TouchXpt2046::init()
{
    gpio_config_t in = {};
    in.mode         = GPIO_MODE_INPUT;
    in.pin_bit_mask = 1ULL << PIN_TOUCH_IRQ;
    in.pull_up_en   = GPIO_PULLUP_ENABLE;   /* T_IRQ is open drain, low when pressed */
    if (gpio_config(&in) != ESP_OK) {
        return PORTUNUS_ERR_GPIO_INIT;
    }
    if (portunus_spi_bus_init() != PORTUNUS_OK) {
        return PORTUNUS_ERR_SPI_INIT;
    }
    spi_device_interface_config_t dev = {};
    dev.clock_speed_hz = kSpiHz;
    dev.mode           = 0;
    dev.spics_io_num   = PIN_TOUCH_CS;
    dev.queue_size     = 1;
    if (spi_bus_add_device(PORTUNUS_SPI_HOST, &dev, &m_dev) != ESP_OK) {
        ESP_LOGE(TAG, "SPI add device failed");
        return PORTUNUS_ERR_SPI_INIT;
    }
    /* One conversion leaves the chip powered down with PENIRQ armed. */
    uint16_t unused = 0;
    if (spi_device_acquire_bus(m_dev, portMAX_DELAY) != ESP_OK) {
        return PORTUNUS_ERR_SPI_TRANSFER;
    }
    const bool ok = sample(CMD_X, &unused);
    spi_device_release_bus(m_dev);
    if (!ok) {
        return PORTUNUS_ERR_SPI_TRANSFER;
    }
    ESP_LOGI(TAG, "XPT2046 ready");
    return PORTUNUS_OK;
}

/* One conversion: the command byte, then 12 bits clocked out MSB first. */
bool TouchXpt2046::sample(uint8_t cmd, uint16_t *out)
{
    spi_transaction_t t = {};
    t.flags      = SPI_TRANS_USE_TXDATA | SPI_TRANS_USE_RXDATA;
    t.length     = 24;
    t.tx_data[0] = cmd;
    if (spi_device_polling_transmit(m_dev, &t) != ESP_OK) {
        return false;
    }
    *out = static_cast<uint16_t>(((t.rx_data[1] << 8) | t.rx_data[2]) >> 3);
    return true;
}

bool TouchXpt2046::read(touch_point_t *out)
{
    if (m_dev == nullptr || out == nullptr ||
        gpio_get_level(static_cast<gpio_num_t>(PIN_TOUCH_IRQ)) != 0) {
        return false;
    }
    uint16_t z1 = 0, z2 = 0, x[3] = {}, y[3] = {};
    if (spi_device_acquire_bus(m_dev, portMAX_DELAY) != ESP_OK) {
        return false;
    }
    bool ok = sample(CMD_Z1, &z1) && sample(CMD_Z2, &z2);
    for (int i = 0; ok && i < 3; ++i) {
        ok = sample(CMD_X, &x[i]) && sample(CMD_Y, &y[i]);
    }
    spi_device_release_bus(m_dev);
    if (!ok || static_cast<int32_t>(z1) + 4095 - static_cast<int32_t>(z2) < kMinPressure) {
        return false;
    }

    touch_cal_t cal = {};
    cal.x_min  = CONFIG_PORTUNUS_TOUCH_X_MIN;
    cal.x_max  = CONFIG_PORTUNUS_TOUCH_X_MAX;
    cal.y_min  = CONFIG_PORTUNUS_TOUCH_Y_MIN;
    cal.y_max  = CONFIG_PORTUNUS_TOUCH_Y_MAX;
#ifdef CONFIG_PORTUNUS_TOUCH_SWAP_XY
    cal.swap_xy = true;
#endif
#ifdef CONFIG_PORTUNUS_TOUCH_INVERT_X
    cal.invert_x = true;
#endif
#ifdef CONFIG_PORTUNUS_TOUCH_INVERT_Y
    cal.invert_y = true;
#endif
    cal.width  = m_width;
    cal.height = m_height;

    const uint16_t rx = touch_median3(x[0], x[1], x[2]);
    const uint16_t ry = touch_median3(y[0], y[1], y[2]);
    *out = touch_map(rx, ry, cal);
#ifdef CONFIG_PORTUNUS_TOUCH_LOG_RAW
    ESP_LOGI(TAG, "raw x=%u y=%u (after swap: %u, %u) -> screen %u,%u",
             rx, ry, cal.swap_xy ? ry : rx, cal.swap_xy ? rx : ry, out->x, out->y);
#endif
    return true;
}
