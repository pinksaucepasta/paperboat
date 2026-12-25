"""config_team_rule.py's hand-made repository is a real one, and its policy edit keeps the file."""
import json
import pathlib
import subprocess
import tempfile
import unittest

import config_team_rule


class TeamRule(unittest.TestCase):
    def test_the_repository_is_one_git_reads(self):
        with tempfile.TemporaryDirectory() as folder:
            for relative, data in config_team_rule.bare_files('rule\n').items():
                path = pathlib.Path(folder) / relative
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(data)
            git = lambda *args: subprocess.run(['git', '--git-dir', folder, *args], check=True, capture_output=True, text=True).stdout
            self.assertEqual('rule\n', git('show', 'main:value.txt'))
            git('fsck', '--strict')

    def test_the_rule_comes_first_and_the_rest_stays(self):
        policy = '{\n  // who\n  "rules": [{"src": ["*"],},],\n  "config_sync": [{"dst": ["tag:a"], "repository": "https://git.example.test//x.git"},],\n}\n'
        edited = json.loads(config_team_rule.with_rule(policy, '/tmp/r.git'))
        self.assertEqual({'dst': ['machine:*'], 'repository': '/tmp/r.git', 'allow_other_repository': False}, edited['config_sync'][0])
        self.assertEqual('https://git.example.test//x.git', edited['config_sync'][1]['repository'])
        self.assertEqual([{'src': ['*']}], edited['rules'])


if __name__ == '__main__':
    unittest.main()
