# Configure an SDK build with -DCMAKE_PROJECT_mooncake_INCLUDE=<this file>.
# Reuse the SDK's compiler settings and static library dependency graph.
function(add_image_mirror_sdk)
  add_library(image_mirror_sdk SHARED "${CMAKE_CURRENT_FUNCTION_LIST_DIR}/bridge.cpp")
  target_include_directories(image_mirror_sdk PRIVATE "$<TARGET_PROPERTY:mooncake_store,INCLUDE_DIRECTORIES>")
  target_compile_definitions(image_mirror_sdk PRIVATE "$<TARGET_PROPERTY:mooncake_store,COMPILE_DEFINITIONS>")
  target_compile_features(image_mirror_sdk PRIVATE cxx_std_20)
  target_link_libraries(image_mirror_sdk PRIVATE mooncake_store)
  set(symbols "${CMAKE_CURRENT_FUNCTION_LIST_DIR}/bridge.map")
  target_link_options(image_mirror_sdk PRIVATE "-Wl,--version-script=${symbols}" "$<$<CONFIG:Release>:-Wl,-s>")
  set_property(TARGET image_mirror_sdk APPEND PROPERTY LINK_DEPENDS "${symbols}")
endfunction()

cmake_language(DEFER CALL add_image_mirror_sdk)
