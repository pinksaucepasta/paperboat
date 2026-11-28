"""console-account-delete's stale sign-in probe must run more than the server's five minutes after the sign-in."""
import json
import tempfile
import types
import unittest
from pathlib import Path
from unittest import mock

import console_pages


class Stop(Exception):
    pass


class StaleSignInProbe(unittest.TestCase):
    def probe_age(self, signup_takes, setup_takes):
        """Seconds between the end of signup and the stale DELETE on a fake clock."""
        clock, seen = [1000.0], {}
        def wait(seconds):
            clock[0] += seconds
        with tempfile.TemporaryDirectory() as directory:
            Path(directory, 'account.json').write_text(json.dumps({'email': 'a@example.test'}))
            def signup(m, label):
                wait(signup_takes)
                seen['signed_in'] = clock[0]
                return directory, directory + '/state.json'
            def machine(m, label, state):
                wait(setup_takes)
                return 'n', 'id', 'p '
            def api(m, state, method, path, body=None):
                seen['age'] = clock[0] - seen['signed_in']
                raise Stop
            fake = mock.MagicMock()
            fake.run_id = 'run1234'
            fake.at.return_value = types.SimpleNamespace(stdout='{"endpoint": "https://x.test"}')
            with mock.patch.multiple(console_pages, signup=signup, machine=machine, api=api, serve=mock.DEFAULT,
                                     fx=mock.DEFAULT, public_url_status=mock.DEFAULT, old_session=mock.DEFAULT), \
                    mock.patch.object(console_pages.time, 'monotonic', lambda: clock[0]), \
                    mock.patch.object(console_pages.time, 'sleep', wait), self.assertRaises(Stop):
                console_pages.console_account_delete(fake)
        return seen['age']

    def test_slow_signup_does_not_shorten_the_wait(self):
        self.assertGreater(self.probe_age(signup_takes=60, setup_takes=100), 300)

    def test_long_setup_needs_no_extra_wait(self):
        self.assertEqual(self.probe_age(signup_takes=60, setup_takes=400), 400)


if __name__ == '__main__':
    unittest.main()
