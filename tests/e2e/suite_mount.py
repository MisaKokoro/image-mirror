"""Own the test suite's host-wide /etc/docker bind until stop."""
import fcntl
import os
from pathlib import Path
import subprocess

from suite_config import CONFIG, STATE

SOURCE = CONFIG / 'etc-docker'
TARGET = Path('/etc/docker')
OWNER = STATE / 'etc-docker.bind'
LOCK = Path('/run/lock/image-mirror-etc-docker.lock')


def mounted():
    # ismount() cannot distinguish a same-filesystem bind from a normal directory.
    return any(line.split()[4] == str(TARGET)
               for line in Path('/proc/self/mountinfo').read_text().splitlines())


def bind():
    with LOCK.open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if mounted():
            if OWNER.exists() and os.path.samefile(TARGET, SOURCE):
                return
            raise RuntimeError(f'{TARGET} 已有其他挂载')
        TARGET.mkdir(parents=True, exist_ok=True)
        # Record intent first so stop can recover after an interrupted start.
        OWNER.touch()
        subprocess.run(['mount', '--bind', SOURCE, TARGET], check=True)


def unbind():
    with LOCK.open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if not OWNER.exists():
            return
        if mounted():
            if not os.path.samefile(TARGET, SOURCE):
                raise RuntimeError(f'{TARGET} 当前挂载来源已变化，预期 {SOURCE}')
            subprocess.run(['umount', TARGET], check=True)
        OWNER.unlink()
