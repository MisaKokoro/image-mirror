"""Standalone TCP Mooncake for image-mirror tests."""
import argparse
import fcntl
import json
import os
import shlex
import socket
import subprocess
import sys
import urllib.request

from suite_config import BASE, ROOT, environment, save, settings, write_mooncake_flags
from suite_process import pid, spawn, stop_service

CLUSTER = ROOT/'standalone-mooncake'
BIN = BASE/'build-mooncake/mooncake-store/src'
HTTP = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def segment_ready(port):
    with HTTP.open(f'http://127.0.0.1:{port+2}/get_segments_detail', timeout=2) as response:
        return any(s['segment_name'] == f'127.0.0.1:{port+4}' and s['status'] == 'OK'
                   for s in json.load(response)['segments'])


def start_cluster(port, binaries, config, state, logs, env):
    # Probe all five ports before storage can register with the master.
    for number in range(port, port+5):
        with socket.socket() as sock:
            sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            try:
                sock.bind(('127.0.0.1', number))
            except OSError as e:
                raise RuntimeError(f'Mooncake 端口 {number} 不可用：{e}') from e
    for name in ('mooncake_master', 'mooncake_client'):
        if not os.access(binaries/name, os.X_OK):
            raise ValueError(f'缺少可执行文件 {binaries/name}')

    def master_ready():
        with socket.create_connection(('127.0.0.1', port+3), timeout=2):
            return True

    spawn('master', [binaries/'mooncake_master', '--flagfile='+str(config/'master.flags')],
          env, master_ready, state=state, logs=logs)
    spawn('storage', [binaries/'mooncake_client', '--flagfile='+str(config/'storage.flags')],
          env, lambda: segment_ready(port), state=state, logs=logs)


def show_endpoints(port):
    master = f'127.0.0.1:{port}'
    metadata = f'http://127.0.0.1:{port+3}/metadata'
    print(f'master   {master}\nmetadata {metadata}')
    print(f'{shlex.quote(str(ROOT/"test.sh"))} init --master {master} --metadata {metadata} --local-ip 127.0.0.1')


def show_logs(state, logs, args):
    names = {'master': 'mooncake_master.INFO', 'storage': 'mooncake-transfer-engine.INFO'}
    files = []
    for service in ([args.service] if args.service else names):
        current = pid(service, state)
        if current is None:
            raise RuntimeError(f'独立 Mooncake {service} 未运行，历史日志见 {logs}')
        path = logs/names[service]
        target = path.resolve(strict=True)
        if target.suffix != f'.{current}':
            raise RuntimeError(f'{path} 当前指向 {target.name}，与运行中的 {service} PID {current} 不匹配')
        print(f'{service} (PID {current}): {target.name}', file=sys.stderr, flush=True)
        files.append(str(path))
    command = ['tail', '-n', str(args.lines)]
    if args.follow:
        command.append('-F')
    os.execvp('tail', [*command, '--', *files])


def main():
    parser = argparse.ArgumentParser(prog='./mooncake.sh', description='管理本目录独立的 Mooncake master 和 storage')
    commands = parser.add_subparsers(dest='action', required=True)
    start = commands.add_parser('start', help='启动本机 TCP 集群并打印接入命令')
    start.add_argument('--port-base', type=int, help='占用五个连续端口，初始值 22701')
    commands.add_parser('status', help='显示本地实例 PID、连接地址和就绪状态')
    view = commands.add_parser('logs', help='查看当前独立集群的 INFO 日志')
    view.add_argument('service', nargs='?', choices=('master', 'storage'), help='默认显示两个进程')
    view.add_argument('-n', '--lines', type=int, default=30, help='每个进程显示的最近行数，默认 30')
    view.add_argument('-f', '--follow', action='store_true', help='持续跟踪日志')
    commands.add_parser('stop', help='停止本脚本管理的内存集群')
    args = parser.parse_args()

    state, logs, config, data = (CLUSTER/name for name in ('state','logs','config','data'))
    if args.action == 'logs':
        if args.lines < 0:
            parser.error('行数必须大于或等于 0')
        show_logs(state, logs, args)
        return
    CLUSTER.mkdir(exist_ok=True)
    with (CLUSTER/'.lock').open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        options = CLUSTER/'options.json'
        previous = json.loads(options.read_text())['port_base'] if options.exists() else 22701
        master, storage = pid('master', state), pid('storage', state)
        if args.action == 'stop':
            stop_service('storage', state)
            stop_service('master', state)
            print('独立 Mooncake 已停止')
            return
        if args.action == 'status' or master or storage:
            print(f'master PID: {master or "stopped"}\nstorage PID: {storage or "stopped"}')
            if not master and not storage:
                return
            if args.action == 'start' and args.port_base not in (None, previous):
                raise ValueError('已有本目录实例在运行；改端口前先执行 ./mooncake.sh stop')
            if not master or not storage or not segment_ready(previous):
                raise RuntimeError(f'独立集群未就绪，见 {logs}；可 stop 后重启')
            show_endpoints(previous)
            return

        port = previous if args.port_base is None else args.port_base
        if not 1 <= port <= 65531:
            parser.error('--port-base 必须为 1 到 65531')
        for directory in (state, logs, config, data):
            directory.mkdir(exist_ok=True)
        write_mooncake_flags(port, config, data)
        env = environment(settings())
        env.update(MC_LOG_DIR=str(logs), MC_YLT_LOG_PATH=str(logs/'rpc.log'))
        try:
            start_cluster(port, BIN, config, state, logs, env)
            save(options, {'port_base': port})
        except BaseException:
            stop_service('storage', state)
            stop_service('master', state)
            raise
        show_endpoints(port)


if __name__ == '__main__':
    try:
        main()
    except (KeyError, OSError, ValueError, RuntimeError, subprocess.SubprocessError) as exc:
        sys.exit(str(exc))
