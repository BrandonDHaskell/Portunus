# drivers/spi_bus: the SPI bus the MFRC522 and the PEU screen and touch
# panel share. Each driver adds its own device; this sets the bus up once.
idf_component_register(
    SRCS "src/spi_bus.cpp"
    INCLUDE_DIRS "include"
    REQUIRES
        portunus_types
    PRIV_REQUIRES
        portunus_config
        driver
)
