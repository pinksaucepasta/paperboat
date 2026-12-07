"""A pool machine that is given back has its Paperboat machine records revoked: circlepool.sh calls the real
cleanup_test_account.py with --pool/--slot, against a stub ssh that stands in for the database host."""
import json
import os
import pathlib
import subprocess
import sys
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent
ID1 = 'machine_11111111-1111-1111-1111-111111111111'
# every call is logged; the SQL on stdin is appended; the database answers with STUB_PSQL_OUT
SSH = """#!/bin/bash
echo "ssh $*" >> "$STUB_LOG"
case "$*" in
  *runuser*psql*) cat >> "$STUB_SQL"; [ -z "${STUB_PSQL_OUT:-}" ] || printf '%s\\n' $STUB_PSQL_OUT; exit 0 ;;
esac
cat > /dev/null 2>&1 || true
"""


class PoolRevokeTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        root = pathlib.Path(directory.name)
        self.home, binary = root / 'home', root / 'bin'
        (self.home / '.ssh' / 'circlepool-claims').mkdir(parents=True)
        (self.home / '.ssh' / 'winpool_controller').write_text('k')
        (self.home / '.ssh' / 'circlepool-claims' / '3').write_text('/work/a\n')
        binary.mkdir()
        (binary / 'ssh').write_text(SSH)
        (binary / 'ssh').chmod(0o755)
        targets = root / 'targets.json'
        targets.write_text(json.dumps({'database_host': 'db', 'pool_jump': 'jump', 'cleanup_accounts': ['user_x'],
                                       'cleanup_protected': '(pbvm|^canary-)'}))
        self.sql = root / 'sql'
        self.env = dict(os.environ, HOME=str(self.home), PATH=f'{binary}:{os.environ["PATH"]}', CIRCLEPOOL_OWNER='/work/a',
                        CIRCLEPOOL_CONFIG_DIR=str(root), STUB_LOG=str(root / 'log'), STUB_SQL=str(self.sql),
                        PB_DEV_TARGETS_FILE=str(targets))
        self.env.pop('POOL_REVOKE_CMD', None)
        self.env.pop('POOL_REVOKE', None)

    def run_in(self, *argv, **extra):
        return subprocess.run(argv, env=dict(self.env, **extra), capture_output=True, text=True, timeout=60, cwd=HERE)

    def test_release_revokes_the_records_of_that_slot(self):
        done = self.run_in('bash', str(HERE / 'circlepool.sh'), 'release', '3', STUB_PSQL_OUT=ID1)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertNotIn('unrecognized arguments', done.stderr)
        self.assertIn(f'circlepool: revoked 1 machine(s): {ID1}', done.stderr)
        sql = self.sql.read_text()
        self.assertIn("m.alias ~ '^circlepool-(.+-)?(3)$'", sql)
        self.assertIn("m.alias !~* '(pbvm|^canary-)'", sql)
        self.assertIn('circlepool-|', sql)  # a throwaway name too, or nothing would be selected
        self.assertIn('UPDATE paperboat.user_machines', sql)

    def test_pool_and_slot_go_together_and_without_them_every_alias_matches(self):
        script = str(HERE / 'cleanup_test_account.py')
        for args in (['--pool', 'circlepool'], ['--slot', '2'], ['--pool', 'circlepool', '--slot', '0'],
                     ['--pool', 'nope', '--slot', '1']):
            self.assertNotEqual(self.run_in(sys.executable, script, '--all', *args).returncode, 0, args)
        self.assertEqual(self.run_in(sys.executable, script, '--prefix', 'test-').returncode, 0)
        self.assertIn("m.alias ~ ''", self.sql.read_text())


if __name__ == '__main__':
    unittest.main()
