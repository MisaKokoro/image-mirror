"""Process lifecycle shared by the suite and the standalone Mooncake launcher."""
import json
import os
from pathlib import Path
import signal
import subprocess
import time

from suite_config import ROOT, STATE, save


def proc_start(pid):
    try:
        fields = Path('/proc', str(pid), 'stat').read_text().rsplit(')', 1)[1].split()
        return None if fields[0] == 'Z' else fields[19]
    except (FileNotFoundError, ProcessLookupError):
        return None


def pid(name, state=STATE):
    path = state/(name+'.pid.json')
    if path.exists():
        record = json.loads(path.read_text())
        start = proc_start(record['pid'])
        if start is not None and start == record['start']:
            return record['pid']
    return None


def spawn(name, args, env, check, *, state=STATE, logs=ROOT/"logs"):
    with (logs/(name+'.log')).open('ab') as log:
        process = subprocess.Popen(args, env=env, cwd=ROOT, stdin=subprocess.DEVNULL,
                                   stdout=log, stderr=subprocess.STDOUT, start_new_session=True)
    save(state/(name+'.pid.json'), {'pid': process.pid, 'start': proc_start(process.pid)})
    for _ in range(80):
        if process.poll() is not None:
            break
        try:
            if check():
                return
        except (OSError, subprocess.SubprocessError):
            pass
        time.sleep(.25)
    raise RuntimeError(f'{name} 未就绪，见 {logs}/{name}.log')


def stop_service(name, state=STATE):
    current = pid(name, state)
    if current:
        os.kill(current, signal.SIGTERM)
        for _ in range(150):
            if not pid(name, state):
                break
            time.sleep(.1)
        else:
            raise RuntimeError(f'{name} 未退出，PID {current}')
    (state/(name+'.pid.json')).unlink(missing_ok=True)
