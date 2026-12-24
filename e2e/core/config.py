"""Where the run points. Environment first, then the operator's local development targets (one field at a time:
the file is never read as a whole into a log, and no value here is a credential)."""
import json
import os
import re
from pathlib import Path
import sys
from urllib.parse import urlsplit

from e2e.core import verdict as V

REPO = Path(__file__).resolve().parents[2]
DEVICE_SMOKE = REPO / 'tools' / 'device-smoke'  # pool scripts, build_devices.py, dev_targets.py
PUBLISHED = REPO / 'e2e' / 'published.json'  # the public addresses users are given; the environment overrides them


def _targets():
    if str(DEVICE_SMOKE) not in sys.path:
        sys.path.insert(0, str(DEVICE_SMOKE))
    import dev_targets
    return dev_targets


def mac_names():
    """The launchd names of an installed Paperboat (tools/device-smoke/mac_names.py)."""
    _targets()
    import mac_names
    return mac_names


def get_setting(key, default=''):
    """A top-level value of the development targets."""
    return _targets().get_setting(key, default)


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


def release_origin():
    """Where the installer downloads releases from (`<origin>/<owner>/<repo>/releases/download/<tag>/<asset>`)."""
    return setting('E2E_RELEASE_ORIGIN', default=published('release_origin')).rstrip('/')


def marketing_origin():
    return setting('E2E_MARKETING_ORIGIN', default=published('marketing_origin')).rstrip('/')


def docs_url():
    """The Docs link the console's sidebar must carry."""
    return setting('E2E_DOCS_URL', default=published('docs_url')).rstrip('/')


def support_mailto():
    """The Support link the console's sidebar must carry: a mailto: address."""
    return setting('E2E_SUPPORT_MAILTO', default=published('support_mailto'))


def mail_domain():
    """The domain of our own test inbox: any address there exists. A run that has none may not invent an address."""
    url = setting('E2E_MAIL_URL', 'SMOKE_MAIL_URL')
    return setting('E2E_MAIL_DOMAIN', default='') or urlsplit(url).hostname


def mail():
    """The disposable inbox's environment for a browser runner: {} (mail.tm) unless E2E_MAIL_URL is set, then our Mailpit:
    E2E_MAIL_URL (the origin of its API; its host is the address domain unless E2E_MAIL_DOMAIN says otherwise) and the
    basic-auth user and password from the lines `user=` / `password=` of the 0600 file E2E_MAIL_CRED. They travel to the
    runner on the driver's stdin, never in argv."""
    url = setting('E2E_MAIL_URL', 'SMOKE_MAIL_URL', default='')
    if not url:
        return {}
    path = Path(setting('E2E_MAIL_CRED', 'SMOKE_MAIL_CRED')).expanduser()
    try:
        lines = dict(line.split('=', 1) for line in path.read_text().splitlines() if '=' in line)
    except OSError:
        raise V.SetupError('cannot read the file E2E_MAIL_CRED names') from None
    if not lines.get('user') or not lines.get('password'):
        raise V.SetupError('E2E_MAIL_CRED needs the lines user= and password=')
    found = {'E2E_MAIL_URL': url, 'E2E_MAIL_USER': lines['user'], 'E2E_MAIL_PASSWORD': lines['password']}
    domain = setting('E2E_MAIL_DOMAIN', default='')
    return {**found, **({'E2E_MAIL_DOMAIN': domain} if domain else {})}


def egress_echo_url():
    """A URL that answers with the caller's public address as plain text: a runner curls it once, so sign-ups are paced per
    client network the way the server limits them. Required: a run without it is refused before any cell starts."""
    return setting('E2E_EGRESS_ECHO_URL', 'SMOKE_EGRESS_ECHO_URL')


def github_fixture_state():
    """The controller's console session of the GitHub-connected fixture account (the operator account): a Playwright
    storage-state file. Only ever read here; a copy goes to the cell's browser runner to mint a short-lived token."""
    return Path(setting('E2E_GITHUB_FIXTURE_STATE', 'SMOKE_OPERATOR_STATE')).expanduser()


def github_config_repo():
    """The name of the fixture account's connected private GitHub config repository: the short name, which is how a recipe
    names it (`owner/` is dropped)."""
    return setting('E2E_GITHUB_CONFIG_REPO', 'SMOKE_CONFIG_REPO').rsplit('/', 1)[-1]


def github_other_repo():
    """owner/name of ANOTHER private repository of the same GitHub account, which a recipe machine's credential must not
    read."""
    value = setting('E2E_GITHUB_OTHER_REPO', 'SMOKE_OTHER_PRIVATE_REPO')
    if not re.fullmatch(r'[A-Za-z0-9._-]{1,100}/[A-Za-z0-9._-]{1,100}', value):
        raise V.SetupError('E2E_GITHUB_OTHER_REPO is owner/name')
    return value
