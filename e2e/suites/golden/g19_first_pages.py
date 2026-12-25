"""G-19: the pages of a first session render with the account's data."""
from e2e.core import platforms as P
from e2e.core.meta import golden


@golden('G-19', title='First-session console pages render with data',
        platforms=(P.WEB,),
        asserts=['home lists the paired machine',
                 'the machine page and its overview, terminals, temporary tunnels, tunnels, files, environment, config, '
                 'usage and logs tabs render for that machine',
                 'temporary tunnels, tunnels, files, terminals, account and API tokens render',
                 'every page settles with no load error, raw value, uncaught page error or 5xx',
                 'sweep: every console route (sections, machine tabs, settings, account) loads with no uncaught page error, '
                 'error boundary or 5xx, and left idle for 30 s requests no endpoint more often than its documented poll allows'],
        timeout=1500, needs=['account', 'devices:1', 'browser'],
        breaks={'machine-removed': 'the machine is removed from the account before its pages are opened'})
def run(t):
    account = t.account()
    machine = t.machine(account, 'host', platform=P.LINUX)
    session = t.browser(account, name='pages')
    if t.broken('machine-removed'):
        status, _ = account.api('DELETE', f'/machines/{machine.machine_id}')
        t.equal(status, 200, 'sabotage: removing the machine')
    with t.step('every first-session page renders with data'):
        session.run('g19_pages', args={'machineId': machine.machine_id, 'machineName': machine.name,
                                       'email': account.email}, timeout=1320)
