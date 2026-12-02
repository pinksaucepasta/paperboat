"""Where the run points. Environment first, then the operator's local development targets (one field at a time:
the file is never read as a whole into a log, and no value here is a credential)."""
import json
import os
from pathlib import Path
import sys

from e2e.core import verdict as V

REPO = Path(__file__).resolve().parents[2]
DEVICE_SMOKE = REPO / 'tools' / 'device-smoke'  # pool scripts, build_devices.py, dev_targets.py
PUBLISHED = REPO / 'e2e' / 'published.json'  # the public addresses users are given; the environment overrides them


def _targets():
    if str(DEVICE_SMOKE) not in sys.path:
        sys.path.insert(0, str(DEVICE_SMOKE))
    import dev_targets
    return dev_targets


def setting(env_name, smoke_name=None, default=None):
    """E2E_* environment, else the named smoke setting, else default. No value and no default is SETUP-FAIL."""
    value = os.environ.get(env_name) or (_targets().smoke_value(smoke_name) if smoke_name else '') or default
    if value is None:
        raise V.SetupError(f'not configured: set {env_name}' + (f' or smoke.{smoke_name}' if smoke_name else ''))
    return value


def console_origin():
    return setting('E2E_CONSOLE_ORIGIN', 'SMOKE_CONSOLE_ORIGIN').rstrip('/')


def api_url():
    return setting('E2E_API_URL', 'SMOKE_OPERATOR_API').rstrip('/')


def published(key):
    return json.loads(PUBLISHED.read_text())[key]


def install_url():
    """The published one-liner, exactly as the docs print it: `curl -fsSL URL | sh` (`irm URL | iex` on Windows)."""
    return setting('E2E_INSTALL_URL', default=published('install_url'))


def marketing_origin():
    return setting('E2E_MARKETING_ORIGIN', default=published('marketing_origin')).rstrip('/')


def docs_url():
    """The Docs link the console's sidebar must carry."""
    return setting('E2E_DOCS_URL', default=published('docs_url')).rstrip('/')


def support_mailto():
    """The Support link the console's sidebar must carry: a mailto: address."""
    return setting('E2E_SUPPORT_MAILTO', default=published('support_mailto'))
