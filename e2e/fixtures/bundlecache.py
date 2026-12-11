"""Packed bundles made once per distinct content on this controller (cells are subprocesses, so the cache is a
directory, not a process memory): `cached(namespace, files, make)` returns make()'s bytes for `files`
[(arcname, path)], keyed by the sha256 of the namespace and every file's name and bytes. The first caller
makes it under an flock and publishes it by os.replace; every later cell reuses the file. Hashing the inputs
(scripts, a few MB) is far cheaper than re-packing and re-gzipping them per cell."""
import fcntl
import hashlib
import os
from pathlib import Path
import threading

CACHE = Path(os.environ.get('E2E_BUNDLE_CACHE') or Path.home() / '.cache' / 'paperboat-e2e' / 'bundles')
_memory = {}
_lock = threading.Lock()


def key_of(namespace, files):
    value = hashlib.sha256()
    value.update(namespace.encode())
    for arcname, path in files:
        value.update(b'\0' + str(arcname).encode() + b'\0')
        with open(path, 'rb') as source:
            while block := source.read(1 << 20):
                value.update(block)
    return value.hexdigest()


def cached(namespace, files, make):
    """make()'s bytes for `files`, made once per content on this controller and memoized in this process."""
    key = key_of(namespace, files)
    with _lock:
        if key in _memory:
            return _memory[key]
    CACHE.mkdir(parents=True, exist_ok=True)
    target = CACHE / f'{key}.tgz'
    with open(CACHE / f'{key}.lock', 'w') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        with _lock:
            if key in _memory:
                return _memory[key]
        if target.is_file():
            data = target.read_bytes()
        else:
            data = make()
            temporary = CACHE / f'.{key}.{os.getpid()}.tmp'
            try:
                temporary.write_bytes(data)
                os.replace(temporary, target)
            finally:
                temporary.unlink(missing_ok=True)
    with _lock:
        _memory[key] = data
    return data
