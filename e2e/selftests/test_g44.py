"""G-44 (shell completion): registered; the bash-completion probe names the package."""
import unittest

from e2e.core import meta, platforms as P
from e2e.suites.golden import g44_completion


class Row(unittest.TestCase):
    def test_registered_with_every_host_platform_and_a_sabotage_switch(self):
        test = meta.load('G-44')
        self.assertIn('G-44', meta.IDS)
        self.assertEqual(tuple(test.platforms), P.HOSTS)
        self.assertEqual(test.needs, ('account', 'devices:2'))
        self.assertIn('daemon-stopped', test.breaks)

    def test_the_bash_completion_probe_names_the_package_to_install(self):
        self.assertIn('apt install bash-completion', g44_completion.BASH_COMPLETION)
        self.assertIn('brew install bash', g44_completion.BASH_COMPLETION)  # the smoke needs bash 4.2+, not macOS's 3.2


if __name__ == '__main__':
    unittest.main()
