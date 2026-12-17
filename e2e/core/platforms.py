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
# tools/device-smoke/circlepool.sh). One name, read here and nowhere else. A run starts runners in this pool only, never a
# circlepool -> linuxpool top-up: linuxpool runs on the same two GitHub accounts as macpool and winpool (their runs share
# one repository's job limit), and a golden run holds 10 Macs and up to 30 Windows hosts there, so Linux runners started
# there take the slots the Mac and Windows cells wait for. Past circlepool's 30, a Linux claim gets a paid Blacksmith VM
# (pool.claim_prepared `on_demand`, hostbudget), which starts in seconds and shares nothing with the other pools.
LINUX_POOL = os.environ.get('E2E_LINUX_POOL') or 'linuxpool'
if LINUX_POOL not in ('linuxpool', 'circlepool'):
    raise SystemExit(f'E2E_LINUX_POOL must be linuxpool or circlepool, not {LINUX_POOL!r}')

# Every pool whose runners serve a Linux claim (fixtures/pool.parse_board): circlepool (CircleCI, free, 30 at once) and
# linuxpool (GitHub). A run starts runners only in LINUX_POOL (fixtures/poolwatch.py).
LINUX_POOLS = ('circlepool', 'linuxpool')

HOSTS = (LINUX, MACOS, WINDOWS)
CONTAINERS = tuple(CONTAINER_IMAGES)
KNOWN = HOSTS + CONTAINERS + (WEB,)
