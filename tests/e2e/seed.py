"""Preheat the suite's converted image and leave one original layer cold."""
import hashlib
import json
from pathlib import Path

from seed_store import Writer
from suite_config import ROOT, connection, registry, settings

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


def seed_layer(store, root, digest, missing):
    with object_path(root, digest).open('rb') as layer:
        if 'sha256:' + hashlib.file_digest(layer, 'sha256').hexdigest() != digest:
            raise ValueError(f'original layer digest mismatch: {digest}')
        if f'blob/{digest}/data' != missing:
            store.write_layer(digest, layer)


def seed_manifest(store, root, originals, descriptor, missing):
    d = descriptor['digest']
    raw = checked(root, d, descriptor.get('size'))
    manifest = json.loads(raw)
    if 'manifests' in manifest:
        for child in manifest['manifests']:
            seed_manifest(store, root, originals, child, missing)
    else:
        for item in [manifest['config'], *manifest['layers']]:
            store.write('meta/' + item['digest'], checked(root, item['digest'], item['size']))
        for layer in manifest['layers']:
            target = layer['annotations'][TARGET_DIGEST]
            seed_layer(store, originals, target, missing)
    store.write('manifest/' + d, raw)


def seed_busybox(store, fixture, originals):
    # fixture is a skopeo dir: export of the ARM64 turboOCI converter output.
    repo, tag = 'library/busybox', '1.36.1'
    ref = f'docker.io/{repo}:{tag}'
    original = tag_digest(originals, repo, tag)
    source_manifest = json.loads(checked(originals, original))
    manifest_bytes = (fixture / 'manifest.json').read_bytes()
    manifest = json.loads(manifest_bytes)
    layers = manifest['layers']
    targets = [layer['annotations'][TARGET_DIGEST] for layer in layers]
    if targets != [item['digest'] for item in source_manifest['layers']] or len(layers) != 1:
        raise ValueError('turboOCI BusyBox target does not match the ARM64 source manifest')
    for item in [manifest['config'], *layers]:
        d = item['digest']
        raw = (fixture / d.removeprefix('sha256:')).read_bytes()
        if len(raw) != item['size'] or 'sha256:' + hashlib.sha256(raw).hexdigest() != d:
            raise ValueError(f'invalid converted descriptor: {d}')
        store.write('meta/' + d, raw)
    seed_layer(store, originals, targets[0], missing=None)
    d = 'sha256:' + hashlib.sha256(manifest_bytes).hexdigest()
    store.write('manifest/' + d, manifest_bytes)
    store.write('ref/' + ref, d.encode())
    return dict(fixture='turbo-busybox', objects=store.count, busybox=d, ref=ref,
                original=original, layer=targets[0], config=manifest['config']['digest'],
                meta=layers[0]['digest'])


def main():
    cfg = settings()
    cache = ROOT / 'registry-data/docker/registry/v2'
    fixture = ROOT / 'fixture/turbo-busybox'
    if fixture.is_dir():
        master, metadata = connection(cfg)
        with Writer(cfg['local_ip'], metadata, master) as store:
            result = seed_busybox(store, fixture, cache)
        (ROOT / 'results/seed.json').write_text(json.dumps(result, indent=2))
        print(f"Preheated {result['ref']} ({result['objects']} Mooncake objects)")
        return
    turbo = ROOT.parent / 'run/registry-data/docker/registry/v2'
    repo = 'obd-baseline'
    cold = tag_digest(cache, repo, 'warm')
    warm = tag_digest(turbo, repo, 'turbo-gzip')
    busy = tag_digest(cache, 'library/busybox', '1.36.1')
    missing_digest = json.loads(checked(cache, cold))['layers'][0]['digest']
    missing = f'blob/{missing_digest}/data'
    master, metadata = connection(cfg)
    with Writer(cfg['local_ip'], metadata, master) as store:
        seed_manifest(store, turbo, cache, {'digest': warm}, missing)
        if store.size(missing) != -704:
            raise RuntimeError(f'expected absent layer: {missing}')
        store.write(f'ref/{registry(cfg)}/{repo}:warm', warm.encode())
        result = dict(objects=store.count, busybox=busy, turbo=warm, cold=cold,
                      missing=missing)
    (ROOT / 'results/seed.json').write_text(json.dumps(result, indent=2))


if __name__ == '__main__':
    main()
