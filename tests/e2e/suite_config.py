"""Configuration shared by the image-mirror test runner, preheater and verifier."""
import argparse
import ipaddress
import json
import os
import re
from urllib.parse import urlsplit
from pathlib import Path

ROOT = Path(__file__).resolve().parent
BASE = ROOT.parent
CONFIG = ROOT / 'config'
STATE = ROOT / 'state'
OPTIONS = ROOT / 'options.json'
MAX_CHUNK_SIZE = 16 << 20
DEFAULTS = dict(master='', metadata='', local_ip='127.0.0.1', mooncake_lib_dir='',
                chunk_size=262144, read_workers=4, info_cache_entries=4096, timeout='10s', tcmu_proxy='', tcmu_registry_url=False, docker_proxy='http://127.0.0.1:7890',
                local_port_base=22401, mirror_listen_host='127.0.0.1', mirror_port=22408,
                registry_listen_host='127.0.0.1', registry_port=22406, api_port=22407, device_tenant=58)


def parse_chunksize(value):
    match = re.fullmatch(r'([0-9]+)(KiB|MiB)?', value, re.IGNORECASE)
    if match:
        unit = (match[2] or '').lower()
        size = int(match[1]) * {'': 1, 'kib': 1024, 'mib': 1024**2}[unit]
        if 1 <= size <= MAX_CHUNK_SIZE:
            return size
    raise argparse.ArgumentTypeError('块大小应为 1 字节至 16 MiB 的整数，可用 KiB 或 MiB 后缀')


def add_chunksize(parser):
    parser.add_argument('--chunksize', '--chunk-size', dest='chunk_size', type=parse_chunksize,
                        help='image-mirror 单次读取窗口（历史布局的块大小），如 1048576 或 1MiB，初始默认值为 256KiB')


def save(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_name(path.name + '.tmp')
    tmp.write_text(json.dumps(value, ensure_ascii=False, indent=2) + '\n')
    tmp.replace(path)


def settings():
    previous = json.loads(OPTIONS.read_text()) if OPTIONS.exists() else {}
    # Carry forward the endpoints of older pool-based suites on first init.
    return {k: previous.get(k, default) for k, default in DEFAULTS.items()}


def endpoint(host, port):
    return f"{'127.0.0.1' if host == '0.0.0.0' else host}:{port}"


def registry(c):
    return endpoint(c['registry_listen_host'], c['registry_port'])


def mirror_url(c):
    return 'http://' + endpoint(c['mirror_listen_host'], c['mirror_port'])


def accelerator_url(c):
    return mirror_url(c) + '/accelerator'


def connection(c):
    p = c['local_port_base']
    return (c['master'] or f'127.0.0.1:{p}',
            c['metadata'] or f'http://127.0.0.1:{p+3}/metadata')


def tcmu_proxy_config(c):
    url = urlsplit(c['tcmu_proxy'])
    if (url.scheme != 'http' or url.username is not None or url.path not in ('', '/')
            or url.query or url.fragment or not url.port):
        raise ValueError('--tcmu-proxy 需要 http://IPv4:端口')
    host = ipaddress.IPv4Address(url.hostname)
    bypass = ['127.0.0.0/255.0.0.0', '[::1]/128']
    for name in ('mirror_listen_host', 'registry_listen_host'):
        addr = ipaddress.IPv4Address(c[name])
        if not addr.is_unspecified and not addr.is_loopback:
            bypass.append(f'{addr}/255.255.255.255')
    return '\n'.join(['strict_chain', 'proxy_dns', *('localnet '+net for net in dict.fromkeys(bypass)),
                      'tcp_read_time_out 10000', 'tcp_connect_time_out 5000',
                      '[ProxyList]', f'http {host} {url.port}', ''])


def validate(c):
    if c['tcmu_proxy']:
        tcmu_proxy_config(c)
    for name in ['local_ip', 'mirror_listen_host', 'registry_listen_host']:
        ipaddress.IPv4Address(c[name])
    if bool(c['master']) != bool(c['metadata']):
        raise ValueError('请同时提供 --master 和 --metadata；本地实例使用 --local-mooncake')
    ports = [c['mirror_port'], c['registry_port'], c['api_port']]
    if not c['master']:
        ports.extend(range(c['local_port_base'], c['local_port_base'] + 5))
    if len(set(ports)) != len(ports) or any(not 1 <= p <= 65535 for p in ports):
        raise ValueError('本地监听端口重复或超出范围')
    if not 1 <= c['chunk_size'] <= MAX_CHUNK_SIZE:
        raise ValueError('chunk-size 必须在 1 到 16777216 之间')
    if not 1 <= c['read_workers'] <= 64 or c['info_cache_entries'] < 0:
        raise ValueError('read-workers 须在 1 到 64 之间，info-cache-entries 须非负')
    if not 1 <= c['device_tenant'] <= 255:
        raise ValueError('device-tenant 须在 1 到 255 之间')


def environment(c):
    env = os.environ.copy()
    libs = [ROOT/'lib', c['mooncake_lib_dir'], BASE/'build-mooncake/mooncake-store/src/shared',
            BASE/'build-mooncake/mooncake-common', BASE/'deps/mooncake/root/usr/lib64',
            env.get('LD_LIBRARY_PATH', '')]
    env['LD_LIBRARY_PATH'] = ':'.join(str(p) for p in libs if p)
    env['PATH'] = f"{ROOT}/bin:{env['PATH']}"
    env.update(MC_LOG_DIR=str(ROOT/'logs'), MC_YLT_LOG_PATH=str(ROOT/'logs/rpc.log'),
               MC_RPC_PROTOCOL='tcp', OTEL_TRACES_EXPORTER='none')
    bypass = [env.get('NO_PROXY', env.get('no_proxy', '')), '127.0.0.1', 'localhost',
              c['registry_listen_host'], c['mirror_listen_host']]
    env['NO_PROXY'] = env['no_proxy'] = ','.join(v for v in bypass if v)
    env.pop('DOCKER_CONTEXT', None)
    return env


def generate(c, *, refresh_hosts=True):
    for name in ['config/client', 'logs', 'results', 'state', 'data/cache', 'data/gzipcache',
                 'data/docker', 'data/containerd', 'data/snapshotter', 'data/mooncake']:
        (ROOT/name).mkdir(parents=True, exist_ok=True)
    if c['tcmu_proxy']:
        (CONFIG/'tcmu-proxychains.conf').write_text(tcmu_proxy_config(c))
    source, mirror = registry(c), mirror_url(c)
    master, metadata = connection(c)
    save(CONFIG/'image-mirror.json', dict(master=master, metadata=metadata, local=c['local_ip'],
         listen=f"{c['mirror_listen_host']}:{c['mirror_port']}", timeout=c['timeout'], chunksize=c['chunk_size'],
         **{'read-workers': c['read_workers'], 'info-cache-entries': c['info_cache_entries']}))
    hosts = CONFIG/'etc-docker'/'certs.d'
    entry = f'[host."{mirror}"]\n  capabilities = ["pull", "resolve"]\n'
    for name, text in [('_default', entry), (source, f'server = "http://{source}"\n'+entry)]:
        (hosts/name).mkdir(parents=True, exist_ok=True)
        path = hosts/name/'hosts.toml'
        if refresh_hosts or not path.exists():
            path.write_text(text)
    if not (CONFIG/'credentials.json').exists():
        save(CONFIG/'credentials.json', {'auths': {}})
    save(CONFIG/'overlaybd.json', {
        'logConfig': {'logLevel': 0, 'logPath': str(ROOT/'logs/overlaybd.log'), 'logSizeMB': 128},
        'cacheConfig': {'cacheType': 'file', 'cacheDir': str(ROOT/'data/cache'), 'cacheSizeGB': 2},
        'gzipCacheConfig': {'enable': True, 'cacheDir': str(ROOT/'data/gzipcache'), 'cacheSizeGB': 1},
        'credentialConfig': {'mode': 'file', 'path': str(CONFIG/'credentials.json')},
        'ioEngine': 0, 'download': {'enable': False}, 'enableAudit': False,
        'p2pConfig': {'enable': True, 'address': accelerator_url(c),
                      **({'useRegistryUrl': True, 'keepLocalCache': True} if c['tcmu_registry_url'] else {})}, 'registryFsVersion': 'v2',
        'serviceConfig': {'enable': True, 'address': f"http://127.0.0.1:{c['api_port']}"}})
    save(CONFIG/'snapshotter.json', {
        'root': str(ROOT/'data/snapshotter'), 'address': str(STATE/'snapshotter.sock'),
        'verbose': 'debug', 'rwMode': 'overlayfs', 'runtimeType': 'docker', 'autoRemoveDev': True,
        'tenant': c['device_tenant'], 'mirrorRegistry': [{'host': source, 'insecure': True}]})
    docker = {
        'hosts': ['unix://'+str(STATE/'docker.sock')], 'data-root': str(ROOT/'data/docker'),
        'exec-root': str(STATE/'de'), 'pidfile': str(STATE/'docker.pid'),
        'containerd': str(STATE/'containerd.sock'), 'containerd-namespace': 'obd-portable',
        'containerd-plugins-namespace': 'obd-portable-plugins', 'features': {'containerd-snapshotter': True},
        'storage-driver': 'overlaybd', 'bridge': 'none', 'iptables': False, 'ip6tables': False,
        'ip-forward': False, 'ip-masq': False, 'insecure-registries': [source], 'debug': True}
    if c['docker_proxy']:
        bypass = dict.fromkeys(['localhost', '127.0.0.1', '::1', source,
                                endpoint(c['mirror_listen_host'], c['mirror_port'])])
        docker['proxies'] = {'http-proxy': c['docker_proxy'], 'https-proxy': c['docker_proxy'],
                             'no-proxy': ','.join(bypass)}
    save(CONFIG/'docker.json', docker)
    (CONFIG/'containerd.toml').write_text(f'''version = 2
root = "{ROOT}/data/containerd"
state = "{STATE}/containerd"
disabled_plugins = ["io.containerd.grpc.v1.cri"]
[grpc]
  address = "{STATE}/containerd.sock"
[debug]
  level = "debug"
[proxy_plugins.overlaybd]
  type = "snapshot"
  address = "{STATE}/snapshotter.sock"
''')
    (CONFIG/'registry.yml').write_text(f'''version: 0.1
log:
  level: debug
storage:
  filesystem:
    rootdirectory: "{ROOT}/registry-data"
http:
  addr: {c['registry_listen_host']}:{c['registry_port']}
''')
    if not c['master']:
        write_mooncake_flags(c['local_port_base'], CONFIG, ROOT/'data/mooncake')


def write_mooncake_flags(p, config, data):
    (config/'master.flags').write_text(f'''--rpc_address=127.0.0.1
--rpc_port={p}
--rpc_thread_num=4
--metrics_port={p+2}
--enable_metric_reporting=false
--enable_http_metadata_server=true
--http_metadata_server_host=127.0.0.1
--http_metadata_server_port={p+3}
--enable_ha=false
--enable_offload=false
--enable_disk_eviction=false
--root_fs_dir={data}
''')
    (config/'storage.flags').write_text(f'''--host=127.0.0.1:{p+4}
--port={p+1}
--metadata_server=http://127.0.0.1:{p+3}/metadata
--master_server_address=127.0.0.1:{p}
--protocol=tcp
--global_segment_size=256MB
--local_buffer_size=16MB
--threads=2
--enable_offload=false
--enable_http_server=false
''')
