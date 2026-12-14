"""G-30: a new account's Logs page (Activity view; /activity redirects to /logs): its start, then the sign-in and the
added machine in order, without polling per row. Every event carries its area, the answer its retention, an unknown area
is refused (400), and the network flow log answers as the plan says (Free: 409 plan_required).

The row asks for "empty state shows, then the first events". The server writes the sign-in event in the same
transaction that creates the account, so a freshly signed-up account's page already holds that one event and the
empty state cannot be reached by signing up. The test accepts either the empty state or exactly that sign-in at
the start, and records which one it saw."""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.suites.golden import common

FLOW_DELAY = 420  # a host reports its flows to the server within about 5 minutes


def flows(t, account, machine):
    """GET /v1/flows of the personal workspace. A plan without flow logs (Free, the plan of a new account) answers 409
    plan_required. A plan with them lists one exec to the machine as an allowed flow of the exec consumer within FLOW_DELAY.
    A denied flow needs a stream the server refuses, which a one-account cell cannot make: it is not asserted here."""
    path = f'/flows?workspace=personal&machine_id={machine.machine_id}'
    status, answer = account.api('GET', path)
    if status == 409:
        t.equal(((answer or {}).get('error') or {}).get('code'), 'plan_required', 'the code GET /v1/flows answers on a plan without flow logs')
        return 'plan_required'
    t.equal(status, 200, 'GET /v1/flows')
    with t.setup('pb login on the machine'):
        common.sign_in(t, machine, account)
    result = machine.pb('exec', machine.name, '--timeout', '60s', '--', 'true', timeout=120)
    t.equal(result.code, 0, f'pb exec to the machine ({result.stderr[-300:]})')

    def listed():
        page = account.data('GET', path + '&consumer=exec')
        return [f for f in page['flows'] if f['protocol'] == 'exec' and f['outcome'] == 'allowed'
                and f['destination']['machine_id'] == machine.machine_id] or None
    t.wait_until(listed, FLOW_DELAY, 'the exec to be listed as an allowed flow of the machine', interval=15)
    return 'listed'


def check_console_pages(t, pages):
    """Judge console_pages.mjs's per-page observations: every top-level nav page opened without the error boundary
    ("Something went wrong"), without a redirect to sign-in and without a 5xx navigation, and showing its page
    header or an empty state. A page that crashed on load fails here, named by its href."""
    problems = []
    for page in pages or []:
        href, path = page.get('href', '?'), page.get('path')
        if page.get('error_boundary'):
            problems.append(f'{href} shows the error boundary ("Something went wrong") at {path}')
        elif page.get('signed_out') or path in ('/login', '/auth/sign-in') or str(path).startswith('/login/'):
            problems.append(f'{href} redirected to sign-in ({path}) instead of opening')
        elif isinstance(page.get('status'), int) and page['status'] >= 500:
            problems.append(f'{href} answered HTTP {page["status"]} at {path}')
        elif page.get('error'):
            problems.append(f'{href}: {page["error"]}')
        elif not (page.get('header') or page.get('empty')):
            problems.append(f'{href} shows neither its page header nor an empty state at {path} (HTTP {page.get("status")})')
    if not pages:
        problems.append('the console checked no pages at all')
    t.check(not problems, 'every console page loads: ' + '; '.join(problems))
    return len(pages or [])


@golden('G-30', title='New account /logs: first state, then sign-in and machine add in order; no per-row polling',
        platforms=(P.WEB,),
        asserts=["/activity redirects to /logs; a new account's Activity view shows the empty state or only its own sign-in",
                 'after pairing a machine, the sign-in and "added the machine <name>" are listed, newest first',
                 'each event has an area and the answer has retention_days (the page shows it); an unknown area is refused with 400',
                 'the network flow log answers as the plan says: 409 plan_required on Free; with flow logs, an exec to the machine '
                 'is listed as an allowed flow within 5 minutes',
                 'an idle page fetches the list at most twice in 65 s and nothing per row', 'no 5xx',
                 'every top-level console page in the nav opens for the signed-in account without the error '
                 'boundary and shows its header or an empty state'],
        timeout=1200, needs=['account', 'devices:1', 'browser'],
        breaks={'machine-not-added': 'no machine is added to the account'})
def run(t):
    account = t.account()
    session = t.browser(account, name='activity')
    with t.step('the activity of a new account'):
        first = session.run('g30_activity', args={'phase': 'first'}, timeout=180)
    t.note('first_state', 'empty' if first['empty'] else f'{first["rows"]} sign-in row(s)')
    machine = None if t.broken('machine-not-added') else t.machine(account, 'added', platform=P.LINUX)
    name = machine.name if machine else t.unique('never')
    with t.step('the first events appear in order without per-row polling'):
        result = session.run('g30_activity', args={'phase': 'events', 'machineName': name}, timeout=360)
    t.note('idle_requests', result.get('idle_requests'))
    if machine:
        with t.step('network flows follow the plan'):
            t.note('flows', flows(t, account, machine))
    with t.step('every console page loads'):
        checked = session.run('console_pages', timeout=300)
        t.note('console_pages_checked', check_console_pages(t, checked.get('pages')))
