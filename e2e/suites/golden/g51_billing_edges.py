"""G-51: billing edge cases, by running the existing smoke checks (tools/device-smoke/fixture_checks.py) unchanged.

Each check makes its own throwaway account(s) and machines (on this cell's Linux host, with the build under test), pays on Stripe's
test-mode pages and deletes everything it made; its receipt and step log become the asserts. See e2e/fixtures/smoke_g51.py."""
import concurrent.futures
import secrets
import time

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import build, smoke_g51 as smoke

# (smoke check id, test-list id, what the user sees, seconds the check may take). Longest first: three run at a time.
CHECKS = (
    ('billing-usage-categories', 'PL-34', 'usage categories: every traffic kind recorded, only charged paths grow the bill, '
                                          'a tunnel download counted as edge bytes', 3300),
    ('billing-topup', 'PL-32', 'top-up: Free refused 409, quantity limits, 200 GB credited once, relayed traffic drawn from it', 3300),
    ('billing-renewal-failure', 'PL-31', 'renewal failure: past due, paid features for 7 days, then Free, recovery by card', 3300),
    ('billing-team-lifecycle', 'PL-33', 'team seats: added mid-cycle charged once, removed keeps the date, cancel and keep-plan', 2400),
    ('billing-sandbox-purchase', 'PL-35', 'cancel and refund: verified catalog, forged webhooks refused, $8 purchase, refund, cancel', 1800),
    ('billing-declined-card', 'PL-30', 'declined card at purchase: stays Free, the decline is named, a good card recovers', 1500),
)
# today's billing changes: (smoke check, step-name fragment, how many steps, what must hold). Fragments are names the smoke writes.
SEAT_CHANGES = (
    ('billing-team-lifecycle', 'L37: keeping the plan keeps the scheduled seat removal', 1,
     'a seat reduction survives cancel then keep-plan (L37)'),
    ('billing-team-lifecycle', 'L38: cancelling', 1, "the Seats section says 'cancelling' next to the scheduled seat count (L38)"),
    ('billing-team-lifecycle', 'L38: renewing', 1, "after keep-plan the Seats section says 'renewing' with the scheduled seat count (L38)"),
    ('billing-team-lifecycle', 'L38: right after Remove seats, without a reload', 1,
     'the scheduled seat count shows at once after Remove seats, and after a reload (L38)'),
    ('billing-team-lifecycle', 'L38: after a reload', 1, 'the scheduled seat count shows after a reload (L38)'),
    ('billing-sandbox-purchase', 'L38: with a Checkout left unpaid, a new one under a new operation ID opens its own Checkout', 1,
     'an abandoned Checkout no longer blocks a new one (L38)'),
    ('billing-sandbox-purchase', 'L38: the abandoned Checkout can no longer be paid', 1, 'the abandoned Checkout can no longer be paid (L38)'),
)
NAMES = {check: (pl, what) for check, pl, what, _ in CHECKS}


@golden('G-51', title='billing edge cases: declined card, renewal failure, top-up, usage categories, cancel and refund, seat reductions',
        platforms=(P.LINUX,),
        asserts=['a declined card at purchase leaves the workspace Free, names the decline, and a good card on the same Checkout recovers (PL-30)',
                 'a declined renewal is past due with paid features for 7 days, then Free, and a card recovers it (PL-31)',
                 'top-up: Free is refused 409, quantity limits hold, 200 GB are credited once and relayed traffic is drawn from it (PL-32)',
                 'usage categories: every traffic kind is recorded, only charged paths grow the bill, a tunnel download counts as edge bytes (PL-34)',
                 'cancel keeps the plan to the paid date, the $8 charge refunds and the invoice list matches (PL-35)',
                 'team seats: an added seat is charged once, a removal keeps the billing date, and a removal survives cancel then keep-plan (PL-33, L37)',
                 'the Seats section shows the scheduled seat count while cancelling, after keep-plan and after a reload, and an abandoned '
                 'Checkout neither blocks a new one nor stays payable (L38)',
                 'every smoke check deleted its throwaway accounts and no fixture container is left on the host'],
        timeout=3600, needs=['devices:1'],
        breaks={'sandbox-key-missing': 'the Stripe sandbox key file the smoke is given does not exist, so refunds and renewal tests fail',
                'container-left': 'a fixture container is left running on the host after the checks'})
def run(t):
    host = t.device('fixtures')
    with t.setup('the fixture host, the build under test and the Stripe sandbox settings'):
        smoke.require_docker(host.host)
        binary = smoke.fixture_binary(host, build.manifest())
        t.note('fixture host', f'{host.label}')
        results = t.dir / 'smoke'
        (results / 'tmp').mkdir(parents=True, exist_ok=True)
        tag = 'g51' + secrets.token_hex(3)  # cell-unique part of every fixture container name
        env = smoke.environment(host.host.alias, binary, results, tag, sabotage_key=t.broken('sandbox-key-missing'))
    # cleanups run last-registered first: interrupt the checks (they delete their accounts), wait for them, then clear the host
    t.cleanup(lambda: smoke.delete_accounts(results, env=env), "delete this cell's throwaway accounts a killed check left")
    t.cleanup(lambda: host.host.run(smoke.clear(tag), timeout=300), "remove this cell's fixture containers from the host")
    pool = concurrent.futures.ThreadPoolExecutor(max_workers=len(CHECKS))
    t.cleanup(lambda: pool.shutdown(wait=True, cancel_futures=True), 'wait for the smoke checks')
    # row timeout 3600 s = checks + one interrupt (smoke.INTERRUPT_WAIT) + 300 s for the cleanups
    runner = smoke.Runner(t.log, env, results, time.monotonic() + 3600 - smoke.INTERRUPT_WAIT - 300)
    t.cleanup(runner.stop, 'interrupt the smoke checks still running (they delete their accounts and containers on interrupt)')
    futures = {check: pool.submit(runner.run, check, seconds) for check, _, _, seconds in CHECKS}

    for check, pl, what, _ in CHECKS:
        with t.step(f'{pl}: {what}', independent=True):
            result = futures[check].result()
            t.check(result.ok, result.failure())
            t.check(result.rows, f'{check}: the receipt says PASS but no step log was kept')
    for check, fragment, count, what in SEAT_CHANGES:
        with t.step(what, independent=True):
            result = futures[check].result()
            problem = smoke.mark_missing(result, fragment, count)
            t.check(not problem, f'{check}: {problem}')
    with t.step('nothing is left on the fixture host'):
        if t.broken('container-left'):
            host.host.run(f'sudo -n docker create --name fx-left-{tag} test-systemd', timeout=120).ok()
        left = host.host.run(smoke.left(tag), timeout=120).ok().stdout.split()
        t.check(not left, f'fixture containers left on the host: {left}')
