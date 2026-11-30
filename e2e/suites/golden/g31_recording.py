"""G-31: a recording opened from a machine tab plays like the one at its own address.

The row says "Terminals tab", but the console's machine Terminals tab lists no recordings (it has only open and
closed sessions); the machine page's Recordings tab is the machine-tab entry, and that is what is driven here."""
import secrets

from e2e.core import platforms as P
from e2e.core.meta import golden


@golden('G-31', title='A recording opened from a machine tab plays under the same rules as /recordings/<id>',
        platforms=(P.WEB,),
        asserts=['a console terminal can be recorded after the vault is created',
                 "the machine's Recordings tab lists it and opens /recordings/<id>",
                 'from the tab and by its address alike: locked until the vault password, a wrong password '
                 'refused, then it plays the recorded output, with the same length', 'no 5xx'],
        timeout=1200, needs=['account', 'devices:1', 'browser'],
        breaks={'replay-unavailable': "the recording's data cannot be fetched when opened from the tab"})
def run(t):
    account = t.account()
    machine = t.machine(account, 'host', platform=P.LINUX)
    session = t.browser(account, name='recorder')
    password = t.secret(f'Vault-{secrets.token_urlsafe(18)}')
    broken = t.broken('replay-unavailable')
    with t.step('record, then play from the machine tab and by address'):
        session.run('g31_recording', args={'machineId': machine.machine_id, 'windows': False, 'tag': t.tag,
                                           'vaultPassword': password, 'breakReplay': broken}, timeout=900)
