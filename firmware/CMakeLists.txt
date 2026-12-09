cmake_minimum_required(VERSION 3.16)

set(EXTRA_COMPONENT_DIRS
    "${CMAKE_CURRENT_LIST_DIR}/../hal/NullPeratorHAL"
    "${CMAKE_CURRENT_LIST_DIR}/../hal/espressif__esp_codec_dev"
)
set(PROJECT_VER "1.2.0")

include($ENV{IDF_PATH}/tools/cmake/project.cmake)
project(nullperator_factory_test)
