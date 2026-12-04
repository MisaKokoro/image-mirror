# Configure an SDK build with -DCMAKE_PROJECT_mooncake_INCLUDE=<this file>.
function(add_image_mirror_sdk)
  add_library(image_mirror_bridge OBJECT "${CMAKE_CURRENT_FUNCTION_LIST_DIR}/../../internal/objectstore/mooncake/bridge.cpp")
  set_target_properties(image_mirror_bridge PROPERTIES POSITION_INDEPENDENT_CODE ON)
  target_include_directories(image_mirror_bridge PRIVATE "${CMAKE_CURRENT_FUNCTION_LIST_DIR}"
    "$<TARGET_PROPERTY:mooncake_store,INCLUDE_DIRECTORIES>")
  target_compile_definitions(image_mirror_bridge PRIVATE "$<TARGET_PROPERTY:mooncake_store,COMPILE_DEFINITIONS>")
  target_compile_features(image_mirror_bridge PRIVATE cxx_std_20)
  target_link_libraries(image_mirror_bridge PRIVATE mooncake_store)

  add_library(image_mirror_sdk SHARED $<TARGET_OBJECTS:image_mirror_bridge>)
  target_link_libraries(image_mirror_sdk PRIVATE mooncake_store)
  set(symbols "${CMAKE_CURRENT_FUNCTION_LIST_DIR}/bridge.map")
  target_link_options(image_mirror_sdk PRIVATE "-Wl,--version-script=${symbols}" "$<$<CONFIG:Release>:-Wl,-s>")
  set_property(TARGET image_mirror_sdk APPEND PROPERTY LINK_DEPENDS "${symbols}")

  if(TARGET asio_static AND NOT BUILD_SHARED_LIBS)
    add_library(image_mirror_bridge_static STATIC $<TARGET_OBJECTS:image_mirror_bridge>)
    set(archives image_mirror_bridge_static mooncake_store cachelib_memory_allocator
                 transfer_engine mooncake_common base asio_static)
    add_custom_target(image_mirror_static_archives DEPENDS ${archives})
    set(inputs "")
    foreach(archive IN LISTS archives)
      string(APPEND inputs "\"$<TARGET_FILE:${archive}>\"\n")
    endforeach()
    file(GENERATE OUTPUT "${CMAKE_BINARY_DIR}/image-mirror-archives.rsp" CONTENT "${inputs}")
  endif()
endfunction()

cmake_language(DEFER CALL add_image_mirror_sdk)
