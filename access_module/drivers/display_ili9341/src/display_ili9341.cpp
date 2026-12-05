#include "display_ili9341.hpp"

#include "display_clip.hpp"
#include "error_codes.hpp"
#include "pin_config.hpp"
#include "spi_bus.hpp"

#include "driver/gpio.h"
#include "esp_attr.h"
#include "esp_log.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"

static const char *TAG = "ili9341";

/* ILI9341 commands (datasheet section 8). */
enum : uint8_t {
    CMD_SWRESET = 0x01,
    CMD_SLPOUT  = 0x11,
    CMD_INVON   = 0x21,
    CMD_DISPOFF = 0x28,
    CMD_DISPON  = 0x29,
    CMD_CASET   = 0x2A,
    CMD_PASET   = 0x2B,
    CMD_RAMWR   = 0x2C,
    CMD_MADCTL  = 0x36,
    CMD_COLMOD  = 0x3A,
};

/* MADCTL bits: row/column exchange (landscape), mirrors, colour order. */
enum : uint8_t { MADCTL_MY = 0x80, MADCTL_MX = 0x40, MADCTL_MV = 0x20, MADCTL_BGR = 0x08 };

/* Pixels per SPI transfer: PORTUNUS_SPI_MAX_TRANSFER bytes. DMA-capable
 * internal RAM; only the FSM task draws, so one buffer is enough. */
static constexpr size_t kChunkPixels = PORTUNUS_SPI_MAX_TRANSFER / sizeof(uint16_t);
DMA_ATTR static uint16_t s_chunk[kChunkPixels];

/* Power, timing and gamma set-up used by most ILI9341 modules (values from
 * the panel vendors' reference init), then 16-bit colour. A delay of 0xFF
 * after a command means 150 ms. */
struct init_cmd_t {
    uint8_t cmd;
    uint8_t len;
    uint8_t data[15];
};
static const init_cmd_t kInit[] = {
    {0xCF, 3,  {0x00, 0xC1, 0x30}},                    /* power control B */
    {0xED, 4,  {0x64, 0x03, 0x12, 0x81}},              /* power on sequence */
    {0xE8, 3,  {0x85, 0x00, 0x78}},                    /* driver timing A */
    {0xCB, 5,  {0x39, 0x2C, 0x00, 0x34, 0x02}},        /* power control A */
    {0xF7, 1,  {0x20}},                                /* pump ratio */
    {0xEA, 2,  {0x00, 0x00}},                          /* driver timing B */
    {0xC0, 1,  {0x23}},                                /* power control 1 */
    {0xC1, 1,  {0x10}},                                /* power control 2 */
    {0xC5, 2,  {0x3E, 0x28}},                          /* VCOM control 1 */
    {0xC7, 1,  {0x86}},                                /* VCOM control 2 */
    {CMD_COLMOD, 1, {0x55}},                           /* 16 bits per pixel */
    {0xB1, 2,  {0x00, 0x18}},                          /* frame rate 79 Hz */
    {0xB6, 3,  {0x08, 0x82, 0x27}},                    /* display function */
    {0xF2, 1,  {0x00}},                                /* 3-gamma off */
    {0x26, 1,  {0x01}},                                /* gamma curve 1 */
    {0xE0, 15, {0x0F, 0x31, 0x2B, 0x0C, 0x0E, 0x08, 0x4E, 0xF1,
                0x37, 0x07, 0x10, 0x03, 0x0E, 0x09, 0x00}},   /* positive gamma */
    {0xE1, 15, {0x00, 0x0E, 0x14, 0x03, 0x11, 0x07, 0x31, 0xC1,
                0x48, 0x08, 0x0F, 0x0C, 0x31, 0x36, 0x0F}},   /* negative gamma */
};

portunus_err_t DisplayIli9341::send(bool is_data, const void *buf, size_t len)
{
    if (len == 0) {
        return PORTUNUS_OK;
    }
    gpio_set_level(static_cast<gpio_num_t>(PIN_LCD_DC), is_data ? 1 : 0);
    spi_transaction_t t = {};
    t.length    = len * 8;
    t.tx_buffer = buf;
    return spi_device_polling_transmit(m_dev, &t) == ESP_OK ? PORTUNUS_OK
                                                            : PORTUNUS_ERR_SPI_TRANSFER;
}

portunus_err_t DisplayIli9341::command(uint8_t cmd, const uint8_t *data, size_t len)
{
    portunus_err_t err = send(false, &cmd, 1);
    if (err == PORTUNUS_OK && data != nullptr) {
        err = send(true, data, len);
    }
    return err;
}

portunus_err_t DisplayIli9341::window(uint16_t x, uint16_t y, uint16_t w, uint16_t h)
{
    const uint16_t x1 = static_cast<uint16_t>(x + w - 1);
    const uint16_t y1 = static_cast<uint16_t>(y + h - 1);
    const uint8_t  col[4] = {static_cast<uint8_t>(x >> 8), static_cast<uint8_t>(x),
                             static_cast<uint8_t>(x1 >> 8), static_cast<uint8_t>(x1)};
    const uint8_t  row[4] = {static_cast<uint8_t>(y >> 8), static_cast<uint8_t>(y),
                             static_cast<uint8_t>(y1 >> 8), static_cast<uint8_t>(y1)};
    portunus_err_t err = command(CMD_CASET, col, sizeof col);
    if (err == PORTUNUS_OK) {
        err = command(CMD_PASET, row, sizeof row);
    }
    if (err == PORTUNUS_OK) {
        err = command(CMD_RAMWR);
    }
    return err;
}

portunus_err_t DisplayIli9341::init()
{
    gpio_config_t out = {};
    out.mode         = GPIO_MODE_OUTPUT;
    out.pin_bit_mask = (1ULL << PIN_LCD_DC) | (1ULL << PIN_LCD_BL);
    if (PIN_LCD_RST >= 0) {
        out.pin_bit_mask |= 1ULL << PIN_LCD_RST;
    }
    if (gpio_config(&out) != ESP_OK) {
        return PORTUNUS_ERR_GPIO_INIT;
    }
    gpio_set_level(static_cast<gpio_num_t>(PIN_LCD_BL), 0);   /* dark until set_power */

    if (portunus_spi_bus_init() != PORTUNUS_OK) {
        return PORTUNUS_ERR_SPI_INIT;
    }
    spi_device_interface_config_t dev = {};
    dev.clock_speed_hz = CONFIG_PORTUNUS_LCD_SPI_MHZ * 1000 * 1000;
    dev.mode           = 0;
    dev.spics_io_num   = PIN_LCD_CS;
    dev.queue_size     = 1;
    if (spi_bus_add_device(PORTUNUS_SPI_HOST, &dev, &m_dev) != ESP_OK) {
        ESP_LOGE(TAG, "SPI add device failed");
        return PORTUNUS_ERR_SPI_INIT;
    }

    if (PIN_LCD_RST >= 0) {
        gpio_set_level(static_cast<gpio_num_t>(PIN_LCD_RST), 0);
        vTaskDelay(pdMS_TO_TICKS(10));
        gpio_set_level(static_cast<gpio_num_t>(PIN_LCD_RST), 1);
        vTaskDelay(pdMS_TO_TICKS(120));
    }

    if (spi_device_acquire_bus(m_dev, portMAX_DELAY) != ESP_OK) {
        return PORTUNUS_ERR_SPI_TRANSFER;
    }
    portunus_err_t err = command(CMD_SWRESET);
    vTaskDelay(pdMS_TO_TICKS(150));
    for (const init_cmd_t &c : kInit) {
        if (err == PORTUNUS_OK) {
            err = command(c.cmd, c.data, c.len);
        }
    }
    uint8_t madctl = MADCTL_MV;
#ifdef CONFIG_PORTUNUS_LCD_FLIP
    madctl |= MADCTL_MX | MADCTL_MY;
#endif
#ifdef CONFIG_PORTUNUS_LCD_BGR
    madctl |= MADCTL_BGR;
#endif
    if (err == PORTUNUS_OK) {
        err = command(CMD_MADCTL, &madctl, 1);
    }
#ifdef CONFIG_PORTUNUS_LCD_INVERT
    if (err == PORTUNUS_OK) {
        err = command(CMD_INVON);
    }
#endif
    if (err == PORTUNUS_OK) {
        err = command(CMD_SLPOUT);
    }
    spi_device_release_bus(m_dev);
    if (err != PORTUNUS_OK) {
        ESP_LOGE(TAG, "Panel init failed (0x%x)", (unsigned)err);
        return err;
    }
    vTaskDelay(pdMS_TO_TICKS(120));   /* sleep out needs 120 ms before more */

    m_ready = true;
    err = fill_rect(0, 0, kWidth, kHeight, 0x0000);
    ESP_LOGI(TAG, "ILI9341 ready: %ux%u, %d MHz", kWidth, kHeight, CONFIG_PORTUNUS_LCD_SPI_MHZ);
    return err;
}

portunus_err_t DisplayIli9341::fill_rect(uint16_t x, uint16_t y, uint16_t w, uint16_t h,
                                         uint16_t rgb565)
{
    if (!m_ready) {
        return PORTUNUS_ERR_NOT_INIT;
    }
    if (!display_clip(x, y, w, h, kWidth, kHeight)) {
        return PORTUNUS_OK;
    }
    size_t left = static_cast<size_t>(w) * h;
    const size_t fill = left < kChunkPixels ? left : kChunkPixels;
    const uint16_t c = display_swap565(rgb565);
    for (size_t i = 0; i < fill; ++i) {
        s_chunk[i] = c;
    }
    if (spi_device_acquire_bus(m_dev, portMAX_DELAY) != ESP_OK) {
        return PORTUNUS_ERR_SPI_TRANSFER;
    }
    portunus_err_t err = window(x, y, w, h);
    while (err == PORTUNUS_OK && left > 0) {
        const size_t n = left < kChunkPixels ? left : kChunkPixels;
        err = send(true, s_chunk, n * sizeof(uint16_t));
        left -= n;
    }
    spi_device_release_bus(m_dev);
    return err;
}

portunus_err_t DisplayIli9341::blit(uint16_t x, uint16_t y, uint16_t w, uint16_t h,
                                    const uint16_t *rgb565)
{
    if (!m_ready) {
        return PORTUNUS_ERR_NOT_INIT;
    }
    if (rgb565 == nullptr) {
        return PORTUNUS_ERR_INVALID_ARG;
    }
    const uint16_t full_w = w;
    if (!display_clip(x, y, w, h, kWidth, kHeight)) {
        return PORTUNUS_OK;
    }
    if (spi_device_acquire_bus(m_dev, portMAX_DELAY) != ESP_OK) {
        return PORTUNUS_ERR_SPI_TRANSFER;
    }
    portunus_err_t err = window(x, y, w, h);
    size_t n = 0;
    for (uint16_t row = 0; row < h && err == PORTUNUS_OK; ++row) {
        const uint16_t *src = rgb565 + static_cast<size_t>(row) * full_w;
        for (uint16_t col = 0; col < w; ++col) {
            s_chunk[n++] = display_swap565(src[col]);
            if (n == kChunkPixels) {
                err = send(true, s_chunk, n * sizeof(uint16_t));
                n   = 0;
                if (err != PORTUNUS_OK) {
                    break;
                }
            }
        }
    }
    if (err == PORTUNUS_OK) {
        err = send(true, s_chunk, n * sizeof(uint16_t));
    }
    spi_device_release_bus(m_dev);
    return err;
}

void DisplayIli9341::set_power(bool on)
{
    if (!m_ready || on == m_on) {
        return;
    }
    if (spi_device_acquire_bus(m_dev, portMAX_DELAY) == ESP_OK) {
        (void)command(on ? CMD_DISPON : CMD_DISPOFF);
        spi_device_release_bus(m_dev);
    }
    gpio_set_level(static_cast<gpio_num_t>(PIN_LCD_BL), on ? 1 : 0);
    m_on = on;
}
