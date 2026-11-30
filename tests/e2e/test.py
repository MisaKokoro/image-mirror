#!/usr/bin/env python3
"""Manage the image-mirror test stack belonging to this directory."""
import argparse
import fcntl
import json
import os
from pathlib import Path
import shutil
import signal
import socket
import subprocess
import sys
import time
import urllib.request

from suite_config import (BASE, CONFIG, OPTIONS, ROOT, STATE, connection, environment,
                          generate, mirror_url, registry, save, settings, validate)

SERVICES = ('master', 'storage', 'mirror', 'mountns', 'registry', 'tcmu', 'snapshotter', 'containerd', 'docker')
LOCAL_HTTP = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def proc_start(pid):
    try:
        fields = Path('/proc', str(pid), 'stat').read_text().rsplit(')', 1)[1].split()
        return None if fields[0] == 'Z' else fields[19]
    except (FileNotFoundError, ProcessLookupError):
        return None


def pid(name):
    path = STATE/(name+'.pid.json')
    if path.exists():
        record = json.loads(path.read_text())
        start = proc_start(record['pid'])
        if start is not None and start == record['start']:
            return record['pid']
    return None


def docker(args):
    return [ROOT/'bin/docker', '--config', CONFIG/'client', '--host', 'unix://'+str(STATE/'docker.sock'), *args]


def ctr(args):
    return [ROOT/'bin/ctr', '--address', STATE/'containerd.sock', '--namespace', 'obd-portable', *args]


def stopped():
    running = [name for name in SERVICES if pid(name)]
    if running:
        raise RuntimeError('已有本目录进程：'+', '.join(running)+'；可用 ./test.sh status 或 stop 管理')


def spawn(name, args, env, check):
    with (ROOT/'logs'/(name+'.log')).open('ab') as log:
        process = subprocess.Popen(args, env=env, cwd=ROOT, stdin=subprocess.DEVNULL,
                                   stdout=log, stderr=subprocess.STDOUT, start_new_session=True)
    save(STATE/(name+'.pid.json'), {'pid': process.pid, 'start': proc_start(process.pid)})
    for _ in range(80):
        if process.poll() is not None:
            break
        try:
            if check():
                return
        except (OSError, subprocess.SubprocessError):
            pass
        time.sleep(.25)
    raise RuntimeError(f'{name} 未就绪，见 logs/{name}.log')


def stop_service(name):
    current = pid(name)
    if current:
        os.kill(current, signal.SIGTERM)
        for _ in range(150):
            if not pid(name):
                break
            time.sleep(.1)
        else:
            raise RuntimeError(f'{name} 未退出，见 logs/{name}.log')
    (STATE/(name+'.pid.json')).unlink(missing_ok=True)


def ready_command(args, env):
    return subprocess.run(args, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=2).returncode == 0


def http_ready(url):
    with LOCAL_HTTP.open(url, timeout=2) as response:
        return response.status == 200


def tcp_ready(port):
    with socket.create_connection(('127.0.0.1', port), 2):
        return True


def doctor(c):
    required = ['bin/'+name for name in ('docker', 'dockerd', 'containerd', 'ctr', 'runc',
                'containerd-shim-runc-v2', 'overlaybd-tcmu', 'overlaybd-snapshotter', 'registry', 'image-mirror')]
    if not c['master']:
        required.extend(str(BASE/'build-mooncake/mooncake-store/src'/n) for n in ('mooncake_master','mooncake_client'))
    for path in required:
        if not os.access(ROOT/path, os.X_OK):
            raise ValueError(f'缺少可执行文件 {path}')
    for tool in ('unshare', 'nsenter', 'mount', 'ldd'):
        if not shutil.which(tool):
            raise ValueError('缺少工具 '+tool)
    for name in ('image-mirror', 'overlaybd-tcmu'):
        out = subprocess.check_output(['ldd', ROOT/'bin'/name], env=environment(c), text=True)
        if 'not found' in out:
            raise ValueError(out)
    subprocess.run([ROOT/'bin/dockerd','--validate','--config-file',CONFIG/'docker.json'],
                   env=environment(c), check=True)
    print('组件、动态库和 dockerd 配置检查通过')


def stop(c):
    env = environment(c)
    if pid('docker') and subprocess.check_output(docker(['ps','-q']), env=env).strip():
        raise RuntimeError('测试 Docker 仍有运行中的容器')
    if pid('containerd') and subprocess.check_output(ctr(['tasks','ls','-q']), env=env).strip():
        raise RuntimeError('测试 containerd 仍有任务')
    mountinfo = Path('/proc',str(pid('mountns') or os.getpid()),'mountinfo')
    if any(row.split()[4].startswith(str(ROOT/'data/snapshotter')+'/') for row in mountinfo.read_text().splitlines()):
        raise RuntimeError('测试 snapshotter 仍有挂载，请等待测试容器清理')
    for name in reversed(SERVICES):
        stop_service(name)


def start(c):
    stopped()
    validate(c)
    generate(c)
    doctor(c)
    for p in Path('/proc').glob('[0-9]*/comm'):
        try:
            if p.read_text().strip() == 'overlaybd-tcmu':
                raise RuntimeError(f'同机已有 TCMU 进程 {p.parent.name}')
        except (FileNotFoundError, ProcessLookupError):
            pass
    env = environment(c)
    try:
        if not c['master']:
            p = c['local_port_base']
            server = BASE/'build-mooncake/mooncake-store/src'
            spawn('master',[server/'mooncake_master','--flagfile='+str(CONFIG/'master.flags')],env,lambda: tcp_ready(p+3))
            def segment_ready():
                with LOCAL_HTTP.open(f'http://127.0.0.1:{p+2}/get_segments_detail', timeout=2) as resp:
                    return any(s['segment_name']==f'127.0.0.1:{p+4}' and s['status']=='OK'
                               for s in json.load(resp)['segments'])
            spawn('storage',[server/'mooncake_client','--flagfile='+str(CONFIG/'storage.flags')],env,segment_ready)
        flags = json.loads((CONFIG/'image-mirror.json').read_text())
        args = [str(item) for key, value in flags.items() for item in ('-'+key,value)]
        spawn('mirror',[ROOT/'bin/image-mirror',*args],env,lambda: http_ready(mirror_url(c)+'/v2/'))
        mounts = CONFIG/'mirror-hosts'/str(c['registry_port'])
        spawn('mountns',['unshare','--mount','--propagation','private','bash','-c',
              'mount --bind "$1" /etc/docker && exec sleep infinity','--',mounts],
              env,lambda: os.path.samefile(mounts,Path('/proc',str(pid('mountns')),'root/etc/docker')))
        ns = ['nsenter','-t',str(pid('mountns')),'-m','--']
        spawn('registry',[*ns,ROOT/'bin/registry','serve',CONFIG/'registry.yml'],env,
              lambda: http_ready('http://'+registry(c)+'/v2/'))
        spawn('tcmu',[*ns,ROOT/'bin/overlaybd-tcmu',CONFIG/'overlaybd.json'],env,lambda: tcp_ready(c['api_port']))
        spawn('snapshotter',[*ns,ROOT/'bin/overlaybd-snapshotter',CONFIG/'snapshotter.json'],env,
              lambda: (STATE/'snapshotter.sock').is_socket())
        spawn('containerd',[*ns,ROOT/'bin/containerd','--config',CONFIG/'containerd.toml'],env,
              lambda: ready_command(ctr(['version']),env))
        spawn('docker',[*ns,ROOT/'bin/dockerd','--config-file',CONFIG/'docker.json'],env,
              lambda: ready_command(docker(['version']),env))
    except BaseException:
        for name in reversed(SERVICES):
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
    for key,helptext in {
        'master':'外部 Mooncake master，host:port', 'metadata':'外部 metadata URL',
        'local_ip':'SDK 使用的本机 IP', 'mooncake_lib_dir':'SDK 动态库搜索路径，可用冒号分隔',
        'prefix':'image-mirror 与预热端共享的 key 前缀', 'chunk_size':'预热块大小（字节）',
        'timeout':'image-mirror 单次读取超时，如 10s', 'mirror_listen_host':'代理监听 IPv4 地址',
        'mirror_port':'代理 HTTP 端口', 'registry_listen_host':'源仓监听 IPv4 地址',
        'registry_port':'源仓端口', 'api_port':'官方 TCMU 本地服务端口',
        'device_tenant':'本机 snapshotter 设备 tenant', 'local_port_base':'本地 Mooncake 的五个连续端口的起点'
    }.items():
        init.add_argument('--'+key.replace('_','-'),type=type(c[key]),help=helptext)
    for name in ('start','stop','status','doctor','seed','verify','docker'):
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
        elif not OPTIONS.exists() or 'prefix' not in json.loads(OPTIONS.read_text()):
            parser.error('请先运行 ./test.sh init 生成 image-mirror 配置')
        elif args.action == 'start':
            start(c)
        elif args.action == 'doctor':
            doctor(c)
        elif args.action == 'seed':
            subprocess.run([sys.executable,ROOT/'seed.py'],env=environment(c),check=True)
        elif args.action == 'verify':
            for mode in ('ranges','busybox','warm','cold'):
                subprocess.run([sys.executable,ROOT/'verify.py',mode],env=environment(c),check=True)


if __name__ == '__main__':
    try:
        main()
    except (ValueError,OSError,RuntimeError,subprocess.SubprocessError) as e:
        sys.exit(str(e))
