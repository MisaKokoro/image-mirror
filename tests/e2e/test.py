#!/usr/bin/env python3
"""Manage the image-mirror test stack belonging to this directory."""
import argparse
from ctypes.util import find_library
import fcntl
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import urllib.request

from local_mooncake import start_cluster
from suite_mount import bind, unbind
from suite_process import pid, spawn, stop_service
from suite_config import (BASE, CONFIG, OPTIONS, ROOT, STATE, add_chunksize, environment,
                          generate, mirror_url, registry, save, settings, validate)

CLIENTS = ('registry', 'tcmu', 'snapshotter', 'containerd', 'docker')
SERVICES = ('master', 'storage', 'mirror', *CLIENTS)
LOCAL_HTTP = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def docker(args):
    return [ROOT/'bin/docker', '--config', CONFIG/'client', '--host', 'unix://'+str(STATE/'docker.sock'), *args]


def ctr(args):
    return [ROOT/'bin/ctr', '--address', STATE/'containerd.sock', '--namespace', 'obd-portable', *args]


def stopped():
    running = [name for name in (*SERVICES, 'mountns') if pid(name)]
    if running:
        raise RuntimeError('已有本目录进程：'+', '.join(running)+'；可用 ./test.sh status 或 stop 管理')


def ready_command(args, env):
    return subprocess.run(args, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=2).returncode == 0


def http_ready(url):
    with LOCAL_HTTP.open(url, timeout=2) as response:
        return response.status == 200


def tcp_ready(port):
    with socket.create_connection(('127.0.0.1', port), 2):
        return True


def tcmu_environment(c, env):
    if not c['tcmu_proxy']:
        return env
    bundled = ROOT/'lib/libproxychains4.so'
    library = str(bundled) if bundled.is_file() else find_library('proxychains4')
    if not library:
        raise ValueError('--tcmu-proxy 需要 proxychains-ng 的 libproxychains4.so，可放在测试目录 lib/ 下')
    preload = ' '.join(filter(None, [library, env.get('LD_PRELOAD')]))
    return dict(env, LD_PRELOAD=preload, PROXYCHAINS_CONF_FILE=str(CONFIG/'tcmu-proxychains.conf'))


def tcmu_binary(c):
    return ROOT/'bin'/('overlaybd-tcmu-registry-url' if c['tcmu_registry_url'] else 'overlaybd-tcmu')


def doctor(c):
    tcmu_environment(c, environment(c))
    required = ['bin/'+name for name in ('docker', 'dockerd', 'containerd', 'ctr', 'runc',
                'containerd-shim-runc-v2', tcmu_binary(c).name, 'overlaybd-snapshotter', 'registry', 'image-mirror')]
    if not c['master']:
        required.extend(str(BASE/'build-mooncake/mooncake-store/src'/n) for n in ('mooncake_master','mooncake_client'))
    for path in required:
        if not os.access(ROOT/path, os.X_OK):
            raise ValueError(f'缺少可执行文件 {path}')
    for tool in ('mount', 'umount', 'ldd'):
        if not shutil.which(tool):
            raise ValueError('缺少工具 '+tool)
    for name in ('image-mirror', tcmu_binary(c).name):
        out = subprocess.check_output(['ldd', ROOT/'bin'/name], env=environment(c), text=True)
        if 'not found' in out:
            raise ValueError(out)
    subprocess.run([ROOT/'bin/dockerd','--validate','--config-file',CONFIG/'docker.json'],
                   env=environment(c), check=True)
    print('组件、动态库和 dockerd 配置检查通过')


def check_idle(c):
    env = environment(c)
    if pid('docker') and subprocess.check_output(docker(['ps','-q']), env=env).strip():
        raise RuntimeError('测试 Docker 仍有运行中的容器')
    if pid('containerd') and subprocess.check_output(ctr(['tasks','ls','-q']), env=env).strip():
        raise RuntimeError('测试 containerd 仍有任务')
    mountinfo = Path('/proc',str(pid('mountns') or os.getpid()),'mountinfo')
    if any(row.split()[4].startswith(str(ROOT/'data/snapshotter')+'/') for row in mountinfo.read_text().splitlines()):
        raise RuntimeError('测试 snapshotter 仍有挂载，请等待测试容器清理')


def stop_clients():
    for name in reversed(CLIENTS):
        stop_service(name)
    # Also release the helper PID recorded by pre-bind versions of the suite.
    stop_service('mountns')
    unbind()


def stop(c):
    check_idle(c)
    stop_clients()
    for name in ('mirror', 'storage', 'master'):
        stop_service(name)


def start_clients(c, env):
    bind()
    spawn('registry',[ROOT/'bin/registry','serve',CONFIG/'registry.yml'],env,
          lambda: http_ready('http://'+registry(c)+'/v2/'))
    spawn('tcmu',[tcmu_binary(c),CONFIG/'overlaybd.json'],tcmu_environment(c, env),
          lambda: tcp_ready(c['api_port']))
    spawn('snapshotter',[ROOT/'bin/overlaybd-snapshotter',CONFIG/'snapshotter.json'],env,
          lambda: (STATE/'snapshotter.sock').is_socket())
    spawn('containerd',[ROOT/'bin/containerd','--config',CONFIG/'containerd.toml'],env,
          lambda: ready_command(ctr(['version']),env))
    spawn('docker',[ROOT/'bin/dockerd','--config-file',CONFIG/'docker.json'],env,
          lambda: ready_command(docker(['version']),env))


def start(c):
    stopped()
    validate(c)
    generate(c, refresh_hosts=False)
    doctor(c)
    for p in Path('/proc').glob('[0-9]*/comm'):
        try:
            if p.read_text().strip() in ('overlaybd-tcmu', 'overlaybd-tcmu-registry-url'[:15]):
                raise RuntimeError(f'同机已有 TCMU 进程 {p.parent.name}')
        except (FileNotFoundError, ProcessLookupError):
            pass
    env = environment(c)
    try:
        if not c['master']:
            start_cluster(c['local_port_base'], BASE/'build-mooncake/mooncake-store/src',
                          CONFIG, STATE, ROOT/'logs', env)
        flags = json.loads((CONFIG/'image-mirror.json').read_text())
        args = [str(item) for key, value in flags.items() for item in ('-'+key,value)]
        mirror_env = env.copy()
        for key in ('HTTP_PROXY', 'HTTPS_PROXY'):
            if c['docker_proxy'] and not (mirror_env.get(key) or mirror_env.get(key.lower())):
                mirror_env[key] = c['docker_proxy']
        spawn('mirror',[ROOT/'bin/image-mirror',*args],mirror_env,lambda: http_ready(mirror_url(c)+'/v2/'))
        start_clients(c, env)
    except BaseException:
        stop_clients()
        for name in ('mirror', 'storage', 'master'):
            stop_service(name)
        raise
    print('image-mirror', mirror_url(c), '  Docker socket', STATE/'docker.sock')


def main():
    os.chdir(ROOT)
    c = settings()
    if sys.argv[1:2] == ['docker']:
        cmd = docker(sys.argv[2:])
        os.execve(cmd[0], cmd, environment(c))
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest='action', required=True)
    init = sub.add_parser('init',help='生成或更新 image-mirror 和客户端配置')
    init.add_argument('--local-mooncake',action='store_true',help='启动和管理本目录专用的本机 Mooncake')
    init.add_argument('--tcmu-registry-url', action=argparse.BooleanOptionalAction, default=None,
                      help='使用定制 TCMU，将首次和后续 Range 统一发往原始 registry URL 对应的 accelerator 入口')
    add_chunksize(init)
    for key,helptext in {
        'master':'外部 Mooncake master，host:port', 'metadata':'外部 metadata URL',
        'local_ip':'SDK 使用的本机 IP', 'mooncake_lib_dir':'SDK 动态库搜索路径，可用冒号分隔',
        'tcmu_proxy':'TCMU 进程出站 HTTP CONNECT 代理，格式 http://IPv4:端口，默认直连',
        'docker_proxy':'测试 dockerd 与 mirror 的 HTTP/HTTPS 出站代理，默认 http://127.0.0.1:7890',
        'read_workers':'Mooncake 并发读 worker 数，1 到 64',
        'info_cache_entries':'缓存的 blob 总长条目数，0 为禁用',
        'timeout':'image-mirror 单次读取超时，如 10s', 'mirror_listen_host':'代理监听 IPv4 地址',
        'mirror_port':'代理 HTTP 端口', 'registry_listen_host':'源仓监听 IPv4 地址',
        'registry_port':'源仓端口', 'api_port':'官方 TCMU 本地服务端口',
        'device_tenant':'本机 snapshotter 设备 tenant', 'local_port_base':'本地 Mooncake 的五个连续端口的起点'
    }.items():
        init.add_argument('--'+key.replace('_','-'),type=type(c[key]),help=helptext)
    seed = sub.add_parser('seed', help='预热指定的 linux/arm64 镜像，省略参数时预热自带 fixture')
    seed.add_argument('--cached', action='store_true', help='从本地保留的镜像重新预热，跳过源仓更新')
    seed.add_argument('images', nargs='*', metavar='REGISTRY/REPO:TAG')
    for name in ('start','stop','status','doctor','verify','docker'):
        sub.add_parser(name)
    args = parser.parse_args()
    if args.action == 'status':
        for name in SERVICES:
            print(f'{name:12} {pid(name) or "stopped"}')
        return
    with (ROOT/'.control.lock').open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        if args.action == 'init':
            stopped()
            if args.local_mooncake and (args.master or args.metadata):
                parser.error('--local-mooncake 与外部 master/metadata 互斥')
            for k in c:
                value = getattr(args,k)
                if value is not None:
                    c[k] = value
            if args.local_mooncake:
                c.update(master='',metadata='')
                if args.local_ip is None:
                    c['local_ip'] = '127.0.0.1'
            validate(c)
            generate(c)
            save(OPTIONS,c)
            print('已生成 config/，Mooncake 模式：'+('外部' if c['master'] else '本机'))
        elif args.action == 'stop':
            stop(c)
        elif not OPTIONS.exists() or 'mirror_port' not in json.loads(OPTIONS.read_text()):
            parser.error('请先运行 ./test.sh init 生成 image-mirror 配置')
        elif args.action == 'start':
            start(c)
        elif args.action == 'doctor':
            doctor(c)
        elif args.action == 'seed':
            if args.cached and not args.images:
                parser.error('--cached 需要指定已预热过的镜像名')
            script = ROOT / ('seed_image.py' if args.images else 'seed.py')
            subprocess.run([sys.executable, script, *(['--cached'] if args.cached else []), *args.images], env=environment(c), check=True)
        elif args.action == 'verify':
            modes = ('ranges','busybox') if (ROOT/'fixture/turbo-busybox').is_dir() else ('ranges','busybox','warm','cold')
            for mode in modes:
                subprocess.run([sys.executable,ROOT/'verify.py',mode],env=environment(c),check=True)


if __name__ == '__main__':
    try:
        main()
    except (ValueError,OSError,RuntimeError,subprocess.SubprocessError) as e:
        sys.exit(str(e))
