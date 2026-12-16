cmake_minimum_required(VERSION 3.22.1)

project(paperboatterminal LANGUAGES CXX)

# libghostty-vt.so is built by mobile/tool/build-libghostty-android.sh into jniLibs (not committed).
add_library(ghostty-vt SHARED IMPORTED)
set_target_properties(
  ghostty-vt
  PROPERTIES IMPORTED_LOCATION
             "${CMAKE_CURRENT_SOURCE_DIR}/../jniLibs/${ANDROID_ABI}/libghostty-vt.so"
)

add_library(paperboatterminal SHARED paperboat_terminal_jni.cpp)

# Headers vendored at mobile/native/libghostty-vt/include (five levels up from src/main/cpp).
target_include_directories(
  paperboatterminal
  PRIVATE "${CMAKE_CURRENT_SOURCE_DIR}/../../../../../native/libghostty-vt/include"
)

# 16 KiB pages (Android 15+).
target_link_options(
  paperboatterminal PRIVATE "-Wl,-z,common-page-size=16384" "-Wl,-z,max-page-size=16384"
)

target_link_libraries(paperboatterminal PRIVATE ghostty-vt log)
