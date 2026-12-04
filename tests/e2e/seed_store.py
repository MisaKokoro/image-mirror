"""Mooncake V1 test writer. Use the Python SDK for hard pin and ref upsert."""
import ctypes
import importlib.util
import mmap
import json
import sysconfig

from suite_config import BASE

try:
    from mooncake import store as sdk
except ModuleNotFoundError as exc:
    if exc.name not in ('mooncake', 'mooncake.store'):
        raise
    # The test kit also supports the locally built SDK without a wheel install.
    path = BASE / 'build-mooncake/mooncake-integration' / ('store' + sysconfig.get_config_var('EXT_SUFFIX'))
    spec = importlib.util.spec_from_file_location('store', path)
    sdk = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(sdk)


class Writer:
    prefix = 'image-mirror/v1/'

    def __init__(self, local, metadata, master):
        self.client = sdk.MooncakeDistributedStore()
        self.buf = None
        self.count = 0
        self.pinned = sdk.ReplicateConfig()
        self.pinned.with_hard_pin = True
        self.evictable = sdk.ReplicateConfig()
        rc = self.client.setup(local, metadata, 0, 32 << 20, 'tcp', '', master)
        if rc:
            self.client.close()
            raise RuntimeError(f'Mooncake setup: {rc}')

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        if self.buf is not None:
            self.client.unregister_buffer(ctypes.addressof(self.buf))
        self.client.close()

    def reserve(self, length):
        if self.buf is None or len(self.buf) < length:
            new = ctypes.create_string_buffer(length)
            rc = self.client.register_buffer(ctypes.addressof(new), length)
            if rc:
                raise RuntimeError(f'register {length} byte buffer: {rc}')
            if self.buf is not None:
                self.client.unregister_buffer(ctypes.addressof(self.buf))
            self.buf = new
        return ctypes.addressof(self.buf)

    def write_layer(self, digest, layer):
        name = self.prefix + f'blob/{digest}/data'
        with mmap.mmap(layer.fileno(), 0, access=mmap.ACCESS_COPY) as source:
            length = len(source)
            address = ctypes.addressof(ctypes.c_char.from_buffer(source))
            rc = self.client.register_buffer(address, length)
            if rc:
                raise RuntimeError(f'register {length} bytes for {name}: {rc}')
            try:
                rc = self.client.put_from(name, address, length, self.evictable)
                if rc not in (0, -705):
                    raise RuntimeError(f'write {name} ({length} bytes): {rc}')
            finally:
                self.client.unregister_buffer(address)
            if self.client.get_size(name) != length:
                raise RuntimeError(f'conflicting or unavailable layer: {name}')
            # Verify immutable duplicates too, without a second layer-sized allocation.
            window = min(4 << 20, length)
            dest = self.reserve(window)
            for offset in range(0, length, window):
                n = min(window, length - offset)
                got = self.client.get_into_ranges([dest], [[name]], [[[0]]], [[[offset]]], [[[n]]])
                if got != [[[n]]] or self.buf[:n] != source[offset:offset+n]:
                    raise RuntimeError(f'layer verification failed: {name} at {offset}')
        self.count += 1

    def size(self, key):
        return self.client.get_size(self.prefix + key)

    def write(self, key, value, *, pin=True):
        name = self.prefix + key
        address = self.reserve(len(value))
        ctypes.memmove(address, value, len(value))
        put = self.client.upsert_from if key.startswith('ref/') else self.client.put_from
        rc = put(name, address, len(value), self.pinned if pin else self.evictable)
        if rc not in (0, -705):
            raise RuntimeError(f'write {key}: {rc}')
        # Some SDKs report success for a duplicate immutable key.
        n = self.size(key)
        if n < 0 or (n != len(value) and not key.endswith('/info')):
            raise RuntimeError(f'conflicting or unavailable object: {key}')
        if self.client.get_into(name, self.reserve(n), n) != n:
            raise RuntimeError(f'cannot verify {key}')
        stored = self.buf[:n]
        if stored != value:
            if key.endswith('/info'):
                actual = json.loads(stored).get('size')
                if type(actual) is int and actual == json.loads(value)['size']:
                    self.count += 1
                    return
            raise RuntimeError(f'conflicting object: {key}')
        self.count += 1
