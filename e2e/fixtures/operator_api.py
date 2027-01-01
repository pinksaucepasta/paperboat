"""The operator API of the configured test environment, for the row that sets the client update floor
(G-64; F14-07). Ported from the deleted device-smoke update_floor.py's Operator and region_drain.Operator:
the credential file (email, password, authenticator key on lines 1-3, mode 600, never printed) signs in
here, in the cell process on the controller; the password never crosses a command line. The API origin is
the run's configured one (`config.api_url()`), never a name of its own.
"""
import base64
import hashlib
import hmac
import http.cookiejar
import json
import time
import urllib.error
import urllib.request
import uuid
from pathlib import Path

from e2e.core import config, verdict as V

POLICY_PATH = '/v1/admin/client-update-policy'


def totp(secret, offset=0, now=None):
    """The RFC 6238 code (30 s steps, 6 digits, SHA-1) an authenticator shows for a base32 secret."""
    step = int((time.time() if now is None else now) // 30) + offset
    key = base64.b32decode(secret.replace(' ', '').upper() + '=' * (-len(secret.replace(' ', '')) % 8))
    mac = hmac.new(key, step.to_bytes(8, 'big'), hashlib.sha1).digest()
    at = mac[-1] & 15
    return '%06d' % ((int.from_bytes(mac[at:at + 4], 'big') & 0x7fffffff) % 1000000)


def credential_path():
    """The operator credential file: $E2E_OPERATOR_CRED / SMOKE_OPERATOR_CRED, else the smoke default."""
    return Path(config.setting('E2E_OPERATOR_CRED', 'SMOKE_OPERATOR_CRED',
                               default='~/.config/paperboat-dev/operator-cred')).expanduser()


class Refused(Exception):
    """The operator API answered with an HTTP status (named, with no body) instead of the expected one."""

    def __init__(self, what, status):
        super().__init__(f'{what}: HTTP {status}')
        self.status = status


class Operator:
    """The operator API over HTTPS with the operator's session cookie and CSRF token."""

    def __init__(self, api, cred, opener=None):
        self.api, self.cred = api.rstrip('/'), Path(cred)
        self.opener = opener or urllib.request.build_opener(
            urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        self.csrf = ''

    def call(self, method, path, body=None, target='client-update-policy', reason=''):
        headers = {'Content-Type': 'application/json'}
        if method != 'GET':
            headers.update({'X-CSRF-Token': self.csrf, 'Idempotency-Key': uuid.uuid4().hex,
                            'Operator-Target': target, 'Operator-Reason': reason})
        request = urllib.request.Request(self.api + path, method=method, headers=headers,
                                         data=json.dumps(body).encode() if body is not None else None)
        try:
            with self.opener.open(request, timeout=30) as response:
                return response.status, json.loads(response.read() or b'null')
        except urllib.error.HTTPError as error:
            return error.code, None
        except (urllib.error.URLError, TimeoutError, ValueError) as error:
            raise V.SetupError(f'the operator API at {self.api} could not be called ({type(error).__name__})') from None

    def login(self):
        try:
            lines = self.cred.read_text().split('\n')
        except OSError:
            raise V.SetupError(f'the operator credential file {self.cred} cannot be read (set E2E_OPERATOR_CRED '
                               'to its path; it holds the operator email, password and authenticator key, mode 600)') from None
        email, password = lines[0], lines[1] if len(lines) > 1 else ''
        secret = lines[2].strip() if len(lines) > 2 else ''
        status, data = self.call('POST', '/v1/operator/login', {'email': email, 'password': password}, reason='golden update floor')
        if status != 200 or not isinstance(data, dict):
            raise Refused('operator login', status)
        self.csrf = data['data']['csrf_token']
        if data['data'].get('mfa') == 'verified':
            return
        if data['data'].get('mfa') != 'verify' or not secret:
            raise V.SetupError('the operator needs a second factor: put the authenticator key on line 3 of the '
                               f'credential file {self.cred} (mfa state: {data["data"].get("mfa")})')
        for offset in (0, 1):  # a code works once per 30 s step: the next step's code is also accepted
            status, data = self.call('POST', '/v1/operator/mfa/verify', {'code': totp(secret, offset)}, reason='golden update floor')
            if status == 200:
                self.csrf = data['data']['csrf_token']
                return
        raise Refused('operator second factor', status)

    def policy(self):
        status, data = self.call('GET', POLICY_PATH)
        if status != 200 or not isinstance(data, dict) or not isinstance(data.get('data'), dict):
            raise Refused('reading the client update policy', status)
        return data['data']

    def set_floor(self, version, reason):
        """Set (or, with '', clear) the minimum supported client version, at the policy's current revision."""
        status, data = self.call('PUT', POLICY_PATH, {
            'expected_revision': self.policy()['revision'], 'minimum_version': version, 'reason': reason},
            reason=reason or 'golden update floor clear')
        if status != 200 or not isinstance(data, dict):
            raise Refused(f'setting the minimum version {version!r}', status)
        return data['data']
