"""One redactor for everything the harness writes to disk: exact registered secrets first, then shapes."""
import re
import threading

SHAPES = [
    # bearer and basic credentials, cookies
    (re.compile(r'(?i)\b(authorization|proxy-authorization|cookie|set-cookie)(["\']?\s*[:=]\s*)[^\r\n]+'),
     r'\1\2[redacted]'),
    # JSON or key=value fields that carry a secret
    (re.compile(r'(?i)("(?:[a-z_]*(?:token|secret|password|credential|private_key|client_secret|dsn|api_key|device_code|user_code)[a-z_]*)"'
                r'\s*:\s*)"(?:[^"\\]|\\.)*"'), r'\1"[redacted]"'),
    (re.compile(r'(?i)\b([A-Z0-9_]*(?:TOKEN|SECRET|PASSWORD|CREDENTIAL|DSN|API_KEY)[A-Z0-9_]*=)\S+'), r'\1[redacted]'),
    # JWT, private keys, Paperboat and Stripe key shapes, sentry DSNs, URLs with credentials
    # `pb login --json` prints the one-time link that approves a sign-in, before any caller can register it
    (re.compile(r'("approval_url"\s*:\s*")[^"]+'), r'\1[redacted]'),
    # the same link as pb prints it for a person; raw Windows terminal output has cursor moves where line ends were
    (re.compile(r'(Open this link on any device to sign in and approve this computer:(?:\s|\x1b\[[0-9;?]*[A-Za-z])+)'
                r'https://[^\s\x1b]+'), r'\1[redacted-link]'),
    # and the user code it prints under the link, which approves the same sign-in
    (re.compile(r'(Code: )[2-9A-HJ-NP-Z]{4}-[2-9A-HJ-NP-Z]{4}'), r'\1[redacted-code]'),
    (re.compile(r'\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+'), '[redacted-jwt]'),
    (re.compile(r'-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----', re.S), '[redacted-key]'),
    (re.compile(r'\b(?:pbat|pbk|pbet|pbrt|pbst|sk_test|sk_live|rk_test|whsec)_[A-Za-z0-9_-]{8,}'), '[redacted-token]'),
    (re.compile(r'(?i)\b([a-z][a-z0-9+.-]*://)[^/\s:@"\']+(?::[^/\s@"\']*)?@'), r'\1[redacted]@'),
    # one-time values in links
    (re.compile(r'(?i)([?&#](?:token|code|ticket|key|secret|sig|signature|state)=)[^&\s"\'<>]+'), r'\1[redacted]'),
    # addresses
    (re.compile(r'\b[A-Za-z0-9._%-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b'), '[redacted-email]'),
]


class Redactor:
    def __init__(self):
        self._secrets = set()
        self._lock = threading.Lock()

    def add(self, value):
        """Register an exact secret. Short values are ignored: replacing them would shred the log."""
        if value and len(str(value)) >= 6:
            with self._lock:
                self._secrets.add(str(value))
        return value

    def __call__(self, text):
        text = str(text)
        with self._lock:
            secrets = sorted(self._secrets, key=len, reverse=True)
        for secret in secrets:
            text = text.replace(secret, '[redacted-secret]')
        for pattern, replacement in SHAPES:
            text = pattern.sub(replacement, text)
        return text
