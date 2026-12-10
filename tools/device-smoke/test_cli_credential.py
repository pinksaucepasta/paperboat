import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import cli_credential

HERE = Path(__file__).resolve().parent


class FileCredential(unittest.TestCase):
    """macOS keeps the CLI sign-in in owner-only files like Linux (cli/internal/config/auth.go daemonReadsKeychain)."""

    def test_the_access_token_comes_from_the_credential_file_and_never_from_the_keychain(self):
        with tempfile.TemporaryDirectory() as home:
            secrets = Path(home, 'credentials/secrets')
            secrets.mkdir(parents=True)
            (secrets / 'profile-ab12-access.secret').write_text('pbat_token_value\n')
            (secrets / 'profile-ab12-refresh.secret').write_text('other')
            with patch.object(cli_credential, 'CONFIG', Path(home)), \
                    patch.object(cli_credential.subprocess, 'run', side_effect=AssertionError('the keychain was asked')):
                self.assertEqual('pbat_token_value', cli_credential.access_token())

    def test_no_file_says_how_to_sign_in(self):
        with tempfile.TemporaryDirectory() as home, patch.object(cli_credential, 'CONFIG', Path(home)), \
                patch.object(cli_credential.subprocess, 'run', side_effect=AssertionError('the keychain was asked')):
            with self.assertRaisesRegex(RuntimeError, 'pb login'):
                cli_credential.access_token()

    def test_no_smoke_script_reads_the_keychain(self):
        for name in ('cli_credential.py', 'bugreport_lifecycle.py', 'config_sync_lifecycle.py'):
            text = (HERE / name).read_text()
            self.assertNotIn('find-generic-password', text, name)
            self.assertNotIn('keychain_tokens', text, name)


if __name__ == '__main__':
    unittest.main()
