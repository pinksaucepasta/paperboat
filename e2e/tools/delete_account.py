"""Delete throwaway accounts whose own cell could not, from the logins the controller kept (fixtures/accounts.py).

    python3 -m e2e.tools.delete_account REF [REF ...]

One at a time, each on a freshly claimed Linux machine of the list, with the same driver the cell's cleanup runs
(suites/golden/browser/account_delete.mjs: remove its machines, delete it signed in as itself, prove the session is
gone). Only a login the harness's own sign-up made (gp-<hex>@...) is taken. Prints the account id and whether it is
deleted; the login goes to the machine over stdin and is never printed. A deleted account's copy is removed."""
import argparse
import json
from pathlib import Path
import re
import shlex
import sys
import time

from e2e.core import meta, verdict as V
from e2e.core.context import T
from e2e.fixtures import accounts, browser, devices

REF = re.compile(r'[a-z0-9-]{1,40}')
THROWAWAY = re.compile(r'gp-[0-9a-f]{10}@[A-Za-z0-9.-]+')


def kept(ref):
    """The record of `ref`, refused unless it is a login the harness's sign-up made."""
    if not REF.fullmatch(ref):
        raise V.SetupError('an account ref is lowercase letters, digits and -')
    try:
        record = json.loads(accounts.kept_login(ref).read_text(encoding='utf-8'))
    except (OSError, ValueError) as problem:
        raise V.SetupError(f'no kept login for {ref}: {type(problem).__name__}') from None
    identity = record.get('identity') or {}
    if not THROWAWAY.fullmatch(str(identity.get('email', ''))):
        raise V.SetupError(f'{ref} is not a login of a throwaway sign-up of this harness: refused')
    return record


def delete(ref, directory):
    """True when the account is gone."""
    record = kept(ref)
    test = meta.Test('G-02', 'delete a leftover throwaway account', ('linux',), ('x',), 900, (), {'x': 'x'}, False,
                     __name__, None)
    t = T(test, 'linux', time.strftime('delete-account-%Y%m%dT%H%M%SZ', time.gmtime()), 1, Path(directory) / ref)
    for key, value in record['identity'].items():
        if accounts.SECRET_KEY.search(key) and isinstance(value, str):
            t.secret(value)
    account = None
    try:
        with t.setup('claim a linux runner for the deletion'):
            runner = browser.BrowserHost(t, devices.acquire(t, 'browser', 'linux'))
            runner.prepare()
        account = accounts.Account(t, runner, record.get('role') or 'owner', ref)
        account.account_id = record.get('account_id') or ''
        runner.must(f'umask 077; mkdir -p {shlex.quote(account.directory)} && cat > {shlex.quote(account.identity_path)}',
                    'place the kept login', input=json.dumps(record['identity']))
        account.delete()
    finally:
        t.run_cleanups()
        for item in t.leftovers:
            print(f'{ref}: left behind: {item}')
    return bool(account and account.deleted)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('refs', nargs='+')
    parser.add_argument('--run-dir', type=Path, default=Path.home() / 'e2e-runs' / 'delete-account')
    options = parser.parse_args(argv)
    failed = 0
    for ref in options.refs:
        account_id = '(unknown)'
        try:
            account_id = kept(ref).get('account_id') or account_id
            gone = delete(ref, options.run_dir)
        except Exception as problem:
            print(f'{ref} {account_id}: NOT deleted: {type(problem).__name__}: {str(problem)[:600]}')
            failed += 1
            continue
        print(f'{ref} {account_id}: {"deleted" if gone else "NOT deleted"}')
        failed += not gone
    return 1 if failed else 0


if __name__ == '__main__':
    sys.exit(main())
