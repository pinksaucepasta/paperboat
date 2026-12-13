"""Platform ids and the one place that pins the stock container images.

The images are the unmodified official ones, and the container rows run exactly those: whatever pb needs on top of
them must come from the published installer. A packed cell's machines (fixtures/packed.py) are images built on top.
"""
import os

LINUX = 'linux'      # systemd, a real host
MACOS = 'macos'      # a real Mac with a GUI session
WINDOWS = 'windows'  # a real Windows host
DEBIAN = 'debian'    # stock container, no systemd
UBUNTU = 'ubuntu'    # stock container, no systemd
ALPINE = 'alpine'    # stock container, no systemd, musl
WEB = 'web'          # browser/console only: one cell covers every OS

# Pinned by tag, here and nowhere else. "ubuntu:<lts>" is Canonical's minimised official image.
CONTAINER_IMAGES = {
    DEBIAN: 'debian:13',
    UBUNTU: 'ubuntu:26.04',
    ALPINE: 'alpine:3.23',
}

# The pool that serves Linux machines and container hosts: linuxpool (GitHub runners) or circlepool (CircleCI machines,
# tools/device-smoke/circlepool.sh). One name, read here and nowhere else.
LINUX_POOL = os.environ.get('E2E_LINUX_POOL') or 'linuxpool'
if LINUX_POOL not in ('linuxpool', 'circlepool'):
    raise SystemExit(f'E2E_LINUX_POOL must be linuxpool or circlepool, not {LINUX_POOL!r}')

# Every pool whose runners serve a Linux claim, in the order a missing one is started on demand (fixtures/pool.py
# start_runners): circlepool first (CircleCI, free, 30 at once), linuxpool (GitHub) when it cannot give them.
LINUX_POOLS = ('circlepool', 'linuxpool')

HOSTS = (LINUX, MACOS, WINDOWS)
CONTAINERS = tuple(CONTAINER_IMAGES)
KNOWN = HOSTS + CONTAINERS + (WEB,)
