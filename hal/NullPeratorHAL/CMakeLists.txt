cmake_minimum_required(VERSION 3.16)

if(NOT COMMAND idf_component_register)
    message(FATAL_ERROR "NullPeratorHAL is an ESP-IDF component. Build examples/basic with idf.py.")
endif()

idf_component_register(
    SRCS
        nullperatorHAL.cpp
        system/system.cpp
        system/io_expander.cpp
        power/power.cpp
        input/input.cpp
        audio/audio.cpp
        audio/codec/es8389.cpp
        display/display.cpp
        imu/imu.cpp
        storage/storage.cpp
        midi/midi.cpp
    INCLUDE_DIRS .
    REQUIRES
        esp_driver_gpio
        esp_driver_i2c
        esp_driver_i2s
        esp_driver_uart
        esp_lcd
        sdmmc
    PRIV_REQUIRES
        esp_driver_spi
        esp_driver_ledc
        esp_adc
        esp_timer
        esp_hw_support
        fatfs
        vfs
        freertos
        log
        espressif__esp_codec_dev
)

target_compile_features(${COMPONENT_LIB} PUBLIC cxx_std_17)
target_compile_options(${COMPONENT_LIB} PRIVATE -Wno-missing-field-initializers)
