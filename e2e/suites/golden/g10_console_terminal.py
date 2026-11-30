"""G-10: the console's browser terminal on a machine of the platform, in Chromium and in WebKit (Safari)."""
from e2e.core import platforms as P
from e2e.core.meta import golden

ENGINES = ('chromium', 'webkit')


@golden('G-10', title='Console terminal: new, echo, resize, scrollback, reload reattaches, second tab (+WebKit)',
        platforms=P.HOSTS,
        asserts=['New terminal on the machine page opens a shell that runs a typed echo',
                 'shrinking the window changes the size the shell reports',
                 'scrollback reaches the first of 150 printed rows',
                 'reloading the tab reattaches the session with that history, and it stays live',
                 'a second tab joins the same session: both see what either types',
                 'a new tab reattaches with history; closing the terminal makes its address read closed',
                 'all of it in Chromium and again in WebKit; no 5xx'],
        timeout=1200, needs=['account', 'devices:1', 'browser'],
        breaks={'machine-offline': 'every Paperboat service of the machine is stopped before the session is reopened'})
def run(t):
    account = t.account()
    session = t.browser(account, name='terminal')
    with t.setup('the browser engines'):
        session.prepare(*ENGINES)
    machine = t.machine(account, 'host')
    # the sabotage switches the whole machine off: it must not depend on what `pb service stop` leaves running
    broken = t.broken('machine-offline')
    for engine in ENGINES:
        args = {'machineId': machine.machine_id, 'windows': machine.is_windows, 'tag': f'{t.tag}{engine[0]}'}
        environment = {'E2E_ENGINE': engine}
        with t.step(f'{engine}: new terminal, echo, resize, scrollback, reload, second tab'):
            opened = session.run('g10_open', args=args, env=environment, timeout=420)
        if broken:
            with t.setup('sabotage: switch the machine off'):
                machine.go_offline()
        with t.step(f'{engine}: a new tab reattaches with history, then close'):
            session.run('g10_reattach', args={**args, **opened}, env=environment, timeout=300)
