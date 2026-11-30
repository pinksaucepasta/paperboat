"""Platform ids and the one place that pins the stock container images.

The images are the unmodified official ones. The harness never builds an image: whatever pb needs on top of
them must come from the published installer.
"""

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

HOSTS = (LINUX, MACOS, WINDOWS)
CONTAINERS = tuple(CONTAINER_IMAGES)
ALL = HOSTS + CONTAINERS
KNOWN = ALL + (WEB,)
