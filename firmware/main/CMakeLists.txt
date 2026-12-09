idf_component_register(
    SRCS
        "factory_main.cpp"
        "activation.cpp"
        "audio_capture.cpp"
        "display_ui.cpp"
        "imu_test.cpp"
        "midi_test.cpp"
        "power_test.cpp"
        "protocol.cpp"
        "psram_test.cpp"
        "sd_test.cpp"
        "wifi_test.cpp"
    INCLUDE_DIRS "."
    REQUIRES
        NullPeratorHAL
        app_update
        esp_app_format
        esp_driver_gpio
        esp_driver_i2c
        esp_driver_i2s
        esp_driver_usb_serial_jtag
        esp_event
        esp_lcd
        esp_netif
        esp_partition
        esp_psram
        esp_timer
        esp_wifi
        json
        nvs_flash
        spi_flash
)

target_compile_features(${COMPONENT_LIB} PRIVATE cxx_std_17)
