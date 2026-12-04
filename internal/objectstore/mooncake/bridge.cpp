//go:build mooncake && mooncake_cpp_shared && !mooncake_static && cgo

#include "bridge.h"
#include "real_client.h"
#include <memory>

struct mirror_store {
    std::shared_ptr<mooncake::RealClient> client;
};

// C++ exceptions must not cross the cgo boundary. Keep SDK error codes intact.
template <typename F>
static auto checked(F fn) noexcept -> decltype(fn()) {
    try {
        return fn();
    } catch (...) {
        return -1;
    }
}

mirror_store *mirror_create() {
    try {
        auto client = mooncake::RealClient::create();
        return client ? new mirror_store{std::move(client)} : nullptr;
    } catch (...) {
        return nullptr;
    }
}
void mirror_destroy(mirror_store *h) {
    checked([&] { h->client->tearDownAll(); return 0; });
    delete h;
}
int mirror_setup(mirror_store *h, const char *local, const char *metadata,
                 const char *protocol, const char *device, const char *master) {
    return checked([&] { return h->client->setup_real(local, metadata, 0, 32 << 20,
                                                     protocol, device, master); });
}
int mirror_register(mirror_store *h, void *buf, size_t length) {
    return checked([&] { return h->client->register_buffer(buf, length); });
}
int mirror_unregister(mirror_store *h, void *buf) {
    return checked([&] { return h->client->unregister_buffer(buf); });
}
int64_t mirror_size(mirror_store *h, const char *key) {
    return checked([&] { return h->client->getSize(key); });
}
int64_t mirror_get(mirror_store *h, const char *key, void *buf, size_t length) {
    return checked([&] { return h->client->get_into(key, buf, length); });
}
int64_t mirror_range(mirror_store *h, const char *key, void *buf, size_t offset, size_t length) {
    return checked([&]() -> int64_t {
        const auto result = h->client->get_into_ranges({buf}, {{key}}, {{{0}}},
                                                       {{{offset}}}, {{{length}}});
        return result.at(0).at(0).at(0);
    });
}
