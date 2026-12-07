#!/usr/bin/env bash
# Run from the image-mirror source root on Linux.
set -euo pipefail
if [[ $# != 2 ]]; then echo "Usage: bash $0 MOONCAKE_SOURCE /path/to/libmooncake_store.so" >&2; exit 2; fi
src=$(realpath "$1")
libdir=$(cd "$(dirname "$2")" && pwd)
lib="$libdir/$(basename "$2")"
store="$src/mooncake-store/include"
ylt="${YLT_INCLUDE:-$src/extern/yalantinglibs/include}"
[[ -f ./internal/objectstore/mooncake/bridge.cpp && -f "$store/real_client.h" && -f "$lib" && "$(basename "$lib")" == libmooncake_store.so ]] || {
    echo "Check the image-mirror branch, Mooncake source and libmooncake_store.so path." >&2; exit 1;
}
[[ -f "$ylt/ylt/coro_http/coro_http_server.hpp" ]] || {
    echo "Initialize extern/yalantinglibs at the SDK's matching revision, or set YLT_INCLUDE to its installed include directory." >&2; exit 1;
}
if ! nm -DC --defined-only "$lib" | grep -F 'mooncake::RealClient::get_into_ranges(' >/dev/null; then
    echo "The supplied library does not export RealClient::get_into_ranges." >&2; exit 1
fi
export LD_LIBRARY_PATH="$libdir${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
deps=$(ldd "$lib")
if grep -F 'not found' <<<"$deps" >&2; then
    echo "Add the matching runtime libraries to LD_LIBRARY_PATH and retry." >&2; exit 1
fi
# Flags for the tested Linux TCP SDK. Override for a differently configured binary.
defs=${SDK_DEFINES-"-DUSE_TCP -DUSE_HTTP -DUSE_URING -DWITH_METRICS -DCONFIG_ERDMA -DYLT_ENABLE_IBV -DSPDIAG_DISABLE -DASIO_DYN_LINK -DASIO_SEPARATE_COMPILATION -DGLOG_USE_GLOG_EXPORT -DGLOG_CUSTOM_PREFIX_SUPPORT"}
inc="$store/cachelib_memory_allocator"
export CGO_CXXFLAGS="${CGO_CXXFLAGS:-} -O2 $defs"
for dir in "$store" "$src/mooncake-common/include" "$src/mooncake-transfer-engine/include" "$inc" "$inc/include" "$inc/fake_include" "$ylt" "$ylt/ylt/thirdparty" "$ylt/ylt/standalone"; do
    if [[ -d "$dir" ]]; then CGO_CXXFLAGS+=" \"-I$dir\""; fi
done
if command -v pkg-config >/dev/null && pkg-config --exists jsoncpp; then
    CGO_CXXFLAGS+=" $(pkg-config --cflags-only-I jsoncpp)"
fi
export CGO_LDFLAGS="${CGO_LDFLAGS:-} \"-L$libdir\""
asio=$(awk '$1 ~ /^libasio\.so(\.|$)/ && $2 == "=>" {print $3; exit}' <<<"$deps")
if [[ -n "$asio" ]]; then CGO_LDFLAGS+=" \"-L$(dirname "$asio")\" -l:$(basename "$asio")"; fi
CGO_ENABLED=1 go build -tags 'mooncake,mooncake_cpp_shared' -o ./image-mirror .
deps=$(ldd -r ./image-mirror 2>&1)
if grep -E 'not found|undefined symbol' <<<"$deps" >&2; then exit 1; fi
grep -F 'libmooncake_store.so =>' <<<"$deps"
