#!/usr/bin/env python3
"""Refuses a release whose configured addresses are not what a published build may carry, and prints them normalised.

usage: tools/release/validate_endpoints.py NAME...     NAME: server release host local-domain ssh-endings

Each NAME reads one environment variable (SERVER_URL, RELEASE_URL, RELEASE_HOST, LOCAL_ACCESS_DOMAIN, SSH_ENDINGS) and prints
`key=value` lines for $GITHUB_OUTPUT. Run by release.yml, tuf-refresh.yml and tuf-rollout.yml.
"""
import os
import re
import sys
from urllib.parse import urlsplit


def url(name, value, path=None):
    """The https origin of value; with path, value must use exactly that path and it is kept."""
    if not value or value != value.strip() or any(c.isspace() for c in value):
        raise ValueError(f"{name} is required and must not contain whitespace")
    parsed = urlsplit(value)
    if (parsed.scheme != "https" or not parsed.hostname or parsed.username or parsed.password or parsed.query
            or parsed.fragment or parsed.port not in (None, 443)):
        raise ValueError(f"{name} must be an HTTPS URL without credentials, query, fragment, or non-default port")
    if path is not None and parsed.path != path:
        raise ValueError(f"{name} must use the exact {path} path")
    if path is None and parsed.path not in ("", "/"):
        raise ValueError(f"{name} must be an HTTPS origin without a path")
    return f"https://{parsed.hostname.lower()}{path or ''}"


def server(env):
    return {"server_url": url("PAPERBOAT_DEFAULT_SERVER_URL", env.get("SERVER_URL", ""))}


def release(env):
    value = url("PAPERBOAT_DEFAULT_RELEASE_URL", env.get("RELEASE_URL", ""), "/tuf")
    return {"release_url": value, "release_base_url": value.removesuffix("/tuf")}


def host(env):
    value = env.get("RELEASE_HOST", "")
    if not value or value != value.strip() or any(c.isspace() for c in value) or "/" in value or ":" in value:
        raise ValueError("PAPERBOAT_RELEASE_HOST must be a canonical SSH host name or IPv4 address")
    return {"release_host": value}


def local_domain(env):
    value = env.get("LOCAL_ACCESS_DOMAIN", "")
    if not re.fullmatch(r"[a-z0-9-]+(\.[a-z0-9-]+)+", value):
        raise ValueError("PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN is required and must be a DNS name")
    return {"local_access_domain": value}


def ssh_endings(env):
    value = env.get("SSH_ENDINGS", "")
    if not re.fullmatch(r"[a-z0-9.-]+(,[a-z0-9.-]+)*", value):
        raise ValueError("PAPERBOAT_DEFAULT_SSH_ENDINGS is required: comma-separated names, the one to show first")
    return {"ssh_endings": value}


CHECKS = {"server": server, "release": release, "host": host, "local-domain": local_domain, "ssh-endings": ssh_endings}


def main(names, env):
    if not names or any(name not in CHECKS for name in names):
        print(f"usage: validate_endpoints.py {' '.join(CHECKS)}", file=sys.stderr)
        return 64
    outputs = {}
    try:
        for name in names:
            outputs |= CHECKS[name](env)
    except ValueError as error:
        print(error, file=sys.stderr)
        return 1
    for key, value in outputs.items():
        print(f"{key}={value}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:], os.environ))
