import argparse
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import build_devices  # noqa: E402


class ApiURLTest(unittest.TestCase):
    def test_accepts_the_api_origin(self):
        self.assertEqual(build_devices.api_url(' https://api.example.test/ '), 'https://api.example.test')

    def test_refuses_userinfo_console_and_non_https(self):
        for value in ('https://user:secret@api.example.test', 'https://user@api.example.test',
                      'https://app.example.test', 'http://api.example.test', 'https://api.example.test/v1'):
            with self.assertRaises(argparse.ArgumentTypeError, msg=value):
                build_devices.api_url(value)


class SentryDSNTest(unittest.TestCase):
    DSN = 'https://key123@errors.example.test/7'

    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.directory = Path(directory.name)
        self.file = self.directory / 'dsn'

    def test_reads_the_file(self):
        self.file.write_text(self.DSN + '\n')
        self.assertEqual(build_devices.sentry_dsn(self.file), self.DSN)

    def test_fails_without_a_dsn_and_never_repeats_the_value(self):
        with self.assertRaisesRegex(RuntimeError, 'not building'):
            build_devices.sentry_dsn(self.file)
        for value in ('', 'not-a-dsn-secretvalue', 'https://secretvalue@host/1 extra', "https://secretvalue'@host/1"):
            self.file.write_text(value)
            with self.assertRaisesRegex(RuntimeError, 'not building') as raised:
                build_devices.sentry_dsn(self.file)
            self.assertNotIn('secretvalue', str(raised.exception))

    def test_a_failed_go_build_does_not_repeat_the_dsn(self):
        self.file.write_text(self.DSN)
        args = argparse.Namespace(revision='HEAD', server_url='https://api.example.test',
                                  output=self.directory / 'out', sentry_dsn_file=self.file)
        with mock.patch.object(build_devices, 'git', return_value='abc123'), \
                mock.patch.object(subprocess, 'run', return_value=subprocess.CompletedProcess([], 1)), \
                self.assertRaisesRegex(RuntimeError, 'go build failed') as raised:
            build_devices.build(args)
        self.assertNotIn('key123', str(raised.exception))
        self.assertFalse((self.directory / 'out' / 'dev-abc123' / 'manifest.json').exists())


if __name__ == '__main__':
    unittest.main()
