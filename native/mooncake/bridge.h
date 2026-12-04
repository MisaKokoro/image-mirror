#pragma once
#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif
typedef struct mirror_store mirror_store;
mirror_store *mirror_create(void);
void mirror_destroy(mirror_store *);
int mirror_setup(mirror_store *, const char *local, const char *metadata,
                 const char *protocol, const char *device, const char *master);
int mirror_register(mirror_store *, void *, size_t);
int mirror_unregister(mirror_store *, void *);
int64_t mirror_size(mirror_store *, const char *key);
int64_t mirror_get(mirror_store *, const char *key, void *buffer, size_t length);
int64_t mirror_range(mirror_store *, const char *key, void *buffer, size_t offset, size_t length);
#ifdef __cplusplus
}
#endif
