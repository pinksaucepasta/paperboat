import re
import subprocess
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent


def verdict(case, output):
    """Runs the script's own grep line for case against one CASE line of output."""
    script = (HERE / 'ssh_refusals.sh').read_text()
    pattern = re.search(r'grep -qE "(CASE %s .*?)" <<<' % case, script).group(1)
    return subprocess.run(['grep', '-qE', pattern], input='CASE %s [%s]\n' % (case, output), text=True).returncode == 0


class SSHDStopped(unittest.TestCase):
    def test_only_the_check_sshd_wording_passes(self):  # P-13
        self.assertTrue(verdict('sshd_stopped', 'pb: Paperboat on the machine could not connect to its SSH server; '
                                'check that Remote Login or sshd is running there, then retry'))
        self.assertFalse(verdict('sshd_stopped', "pb: the machine's SSH server closed the connection before answering"))
        self.assertFalse(verdict('sshd_stopped', 'pb: SSH is not set up on this machine yet'))
        self.assertFalse(verdict('sshd_stopped', "pb: Paperboat's connection to the machine closed before its SSH server "
                                 'answered (no bytes came back'))


if __name__ == '__main__':
    unittest.main()
