#!/bin/sh
# Build the native Linux TCP mirror against the configured Mooncake build.
set -eu
if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then
    echo "Usage: $0 SDK_BUILD [output]" >&2
    exit 2
fi
sdk_build=$(cd "$1" && pwd)
output=$(realpath -m "${2:-image-mirror}")
repo=$(cd "$(dirname "$0")/../.." && pwd)
cmake --build "$sdk_build" --target image_mirror_static_archives --parallel
# Use the SDK archives chosen by CMake and the system libraries' private
# dependencies. The linker group handles circular references between archives.
system_libs=$(pkg-config --static --libs libcurl libglog libibverbs)
response=$(mktemp /tmp/image-mirror-link.XXXXXXXX)
trap 'rm -f "$response"' EXIT
{
    echo '-static'
    echo '-Wl,--start-group'
    # Mooncake reads glog flags in a global constructor when MC_LOG_DIR is set.
    # Load the flags and logging constructors before the SDK's constructors.
    echo '-Wl,--whole-archive -lgflags -lglog -Wl,--no-whole-archive'
    cat "$sdk_build/image-mirror-archives.rsp"
    echo '-lxxhash -lzstd -luring -lyaml-cpp -ljsoncpp -lnuma -lgflags'
    printf '%s\n' "$system_libs" "${IMAGE_MIRROR_EXTRA_LIBS:-}"
    echo '-ldl -lpthread -lm -Wl,--end-group'
} > "$response"
cd "$repo"
CGO_ENABLED=1 go build -tags 'mooncake,mooncake_static,netgo,osusergo' \
    -ldflags="-s -w -linkmode=external -extld=${CXX:-c++} -extldflags=@$response" \
    -o "$output" .
