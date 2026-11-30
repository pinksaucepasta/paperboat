"""G-30: a new account's activity page: its start, then the sign-in and the added machine in order, without
polling per row.

The row asks for "empty state shows, then the first events". The server writes the sign-in event in the same
transaction that creates the account, so a freshly signed-up account's page already holds that one event and the
empty state cannot be reached by signing up. The test accepts either the empty state or exactly that sign-in at
the start, and records which one it saw."""
from e2e.core import platforms as P
from e2e.core.meta import golden


@golden('G-30', title='New account /activity: first state, then sign-in and machine add in order; no per-row polling',
        platforms=(P.WEB,),
        asserts=["a new account's /activity shows the empty state or only its own sign-in",
                 'after pairing a machine, the sign-in and "added the machine <name>" are listed, newest first',
                 'an idle page fetches the list at most twice in 65 s and nothing per row', 'no 5xx'],
        timeout=900, needs=['account', 'devices:1', 'browser'],
        breaks={'machine-not-added': 'no machine is added to the account'})
def run(t):
    account = t.account()
    session = t.browser(account, name='activity')
    with t.step('the activity of a new account'):
        first = session.run('g30_activity', args={'phase': 'first'}, timeout=180)
    t.note('first_state', 'empty' if first['empty'] else f'{first["rows"]} sign-in row(s)')
    if t.broken('machine-not-added'):
        name = t.unique('never')
    else:
        name = t.machine(account, 'added', platform=P.LINUX).name
    with t.step('the first events appear in order without per-row polling'):
        result = session.run('g30_activity', args={'phase': 'events', 'machineName': name}, timeout=360)
    t.note('idle_requests', result.get('idle_requests'))
