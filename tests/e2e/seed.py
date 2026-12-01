"""Preheat the suite's converted image and leave one original chunk cold."""
import hashlib
import json
from pathlib import Path

from seed_store import Writer
from suite_config import MAX_CHUNK_SIZE, ROOT, connection, registry, settings

TARGET_DIGEST = 'containerd.io/snapshot/overlaybd/turbo-oci/target-digest'


def tag_digest(root, repo, tag):
    return (root / 'repositories' / repo / '_manifests/tags' / tag / 'current/link').read_text()


def object_path(root, digest):
    algo, hex_digest = digest.split(':', 1)
    if algo != 'sha256' or len(hex_digest) != 64:
        raise ValueError(f'invalid fixture digest {digest}')
    return root / 'blobs/sha256' / hex_digest[:2] / hex_digest / 'data'


def checked(root, digest, size=None):
    raw = object_path(root, digest).read_bytes()
    if 'sha256:' + hashlib.sha256(raw).hexdigest() != digest or (size is not None and len(raw) != size):
        raise ValueError(f'descriptor mismatch: {digest}')
    return raw


def seed_layer(store, root, digest, block, missing):
    with object_path(root, digest).open('rb') as layer:
        if 'sha256:' + hashlib.file_digest(layer, 'sha256').hexdigest() != digest:
            raise ValueError(f'original layer digest mismatch: {digest}')
        length = layer.seek(0, 2)
        layer.seek(0)
        store.write(f'blob/{digest}/info', json.dumps({'size': length}).encode())
        for start in range(0, length, block):
            chunk = layer.read(block)
            if len(chunk) != min(block, length - start):
                raise ValueError(f'truncated layer: {digest}')
            key = f'blob/{digest}/chunks/{block}/{start // block}'
            if key != missing:
                store.write(key, chunk, pin=False)


def seed_manifest(store, root, originals, descriptor, block, missing):
    d = descriptor['digest']
    raw = checked(root, d, descriptor.get('size'))
    manifest = json.loads(raw)
    if 'manifests' in manifest:
        for child in manifest['manifests']:
            seed_manifest(store, root, originals, child, block, missing)
    else:
        for item in [manifest['config'], *manifest['layers']]:
            store.write('meta/' + item['digest'], checked(root, item['digest'], item['size']))
        for layer in manifest['layers']:
            target = layer['annotations'][TARGET_DIGEST]
            seed_layer(store, originals, target, block, missing)
    store.write('manifest/' + d, raw)


def main():
    cfg = settings()
    block = cfg['chunk_size']
    if type(block) is not int or not 1 <= block <= MAX_CHUNK_SIZE:
        raise ValueError('invalid chunk size')
    cache = ROOT / 'registry-data/docker/registry/v2'
    turbo = ROOT.parent / 'run/registry-data/docker/registry/v2'
    repo = 'obd-baseline'
    cold = tag_digest(cache, repo, 'warm')
    warm = tag_digest(turbo, repo, 'turbo-gzip')
    busy = tag_digest(cache, 'library/busybox', '1.36.1')
    missing_digest = json.loads(checked(cache, cold))['layers'][0]['digest']
    missing = f'blob/{missing_digest}/chunks/{block}/0'
    master, metadata = connection(cfg)
    with Writer(cfg['local_ip'], metadata, master) as store:
        seed_manifest(store, turbo, cache, {'digest': warm}, block, missing)
        if store.size(missing) != -704:
            raise RuntimeError(f'expected absent chunk: {missing}')
        store.write(f'ref/{registry(cfg)}/{repo}:warm', warm.encode())
        result = dict(objects=store.count, busybox=busy, turbo=warm, cold=cold,
                      missing=missing, missingChunkSize=block)
    (ROOT / 'results/seed.json').write_text(json.dumps(result, indent=2))


if __name__ == '__main__':
    main()
