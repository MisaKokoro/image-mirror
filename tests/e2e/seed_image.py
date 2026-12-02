"""Stage a linux/arm64 source image, convert it locally and publish its Mooncake V1 ref."""
import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
import tempfile
from pathlib import Path

from seed import TARGET_DIGEST, checked, seed_manifest, tag_digest
from seed_store import Writer
from suite_config import ROOT, connection, registry, settings


def image_ref(value):
    host, sep, path_tag = value.partition('/')
    path, colon, tag = path_tag.rpartition(':')
    if (not sep or not colon or not path or '@' in value or '://' in value
            or not ('.' in host or ':' in host or host == 'localhost')
            or not re.fullmatch(r'[\w][\w.-]{0,127}', tag, re.ASCII)):
        raise argparse.ArgumentTypeError(f'请指定完整镜像名和 tag，例如 docker.io/library/alpine:3.21，收到 {value!r}')
    if host in ('registry-1.docker.io', 'index.docker.io'):
        host = 'docker.io'
    if host == 'docker.io' and '/' not in path:
        raise argparse.ArgumentTypeError('请写出 Docker Hub 命名空间，例如 docker.io/library/alpine:3.21')
    return f'{host}/{path}:{tag}'


def preheat(ref, cfg, convertor, env, cached):
    endpoint = registry(cfg)
    root = ROOT / 'registry-data/docker/registry/v2'
    repo = 'image-mirror-preheat/' + hashlib.sha256(ref.encode()).hexdigest()
    stage = f'{endpoint}/{repo}'
    if not cached:
        # Select one runnable manifest and retain its compressed layer digests.
        copy = ['skopeo', '--override-os', 'linux', '--override-arch', 'arm64', 'copy',
                '--multi-arch', 'system', '--preserve-digests', '--retry-times', '2',
                '--dest-tls-verify=false']
        if ref.split('/')[0] == endpoint:
            copy.append('--src-tls-verify=false')
        subprocess.run([*copy, 'docker://'+ref, 'docker://'+stage+':source'], env=env, check=True)
    try:
        source = tag_digest(root, repo, 'source')
    except FileNotFoundError as exc:
        raise ValueError(f'{ref} 没有本地源镜像，请先运行 ./test.sh seed {ref}') from exc
    manifest = json.loads(checked(root, source))
    config = manifest['config']
    platform = json.loads(checked(root, config['digest'], config['size']))
    if (platform.get('os'), platform.get('architecture')) != ('linux', 'arm64'):
        raise ValueError(f'{ref} 没有选中 linux/arm64 镜像')
    output = 'turbo-' + source.split(':')[1]
    try:
        converted = tag_digest(root, repo, output)
    except FileNotFoundError:
        if not os.access(convertor, os.X_OK):
            raise FileNotFoundError('需要官方 OverlayBD snapshotter convertor 才能转换新镜像')
        with tempfile.TemporaryDirectory(prefix='turbooci-', dir=ROOT/'data') as tmp:
            subprocess.run([convertor, '--plain', '-r', stage, '--input-digest', source,
                            '--turboOCI', output, '-d', tmp], env=env, check=True)
        converted = tag_digest(root, repo, output)
    turbo = json.loads(checked(root, converted))
    targets = [item['annotations'][TARGET_DIGEST] for item in turbo['layers']]
    if targets != [item['digest'] for item in manifest['layers']]:
        raise ValueError(f'{ref} 的 turboOCI 层与源镜像不匹配')
    master, metadata = connection(cfg)
    with Writer(cfg['local_ip'], metadata, master) as store:
        seed_manifest(store, root, root, {'digest': converted}, cfg['chunk_size'], missing=None)
        store.write('ref/' + ref, converted.encode())
        print(f'Preheated {ref} -> {converted} (linux/arm64, {len(targets)} layers, '
              f'{store.count} Mooncake writes, chunksize={cfg["chunk_size"]})', flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--cached', action='store_true')
    parser.add_argument('images', nargs='+', type=image_ref)
    args = parser.parse_args()
    cfg = settings()
    convertor = ROOT/'official/rpm/opt/overlaybd/snapshotter/convertor'
    if not convertor.is_file():
        convertor = shutil.which('convertor') or Path('/opt/overlaybd/snapshotter/convertor')
    if not args.cached and not shutil.which('skopeo'):
        parser.error('从源仓复制镜像需要 skopeo')
    env = os.environ.copy()
    for proxy in ('HTTP_PROXY', 'HTTPS_PROXY'):
        if cfg['docker_proxy'] and not (env.get(proxy) or env.get(proxy.lower())):
            env[proxy] = cfg['docker_proxy']
    for ref in args.images:
        preheat(ref, cfg, convertor, env, args.cached)


if __name__ == '__main__':
    main()
