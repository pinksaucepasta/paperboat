"""G-19 console sweep: the route list and the poll table of browser/sweep.mjs match the console source, and the judgement
(run in node) flags a request loop and passes the documented polls. A new route in console/lib/sections.ts, a new page
under console/app or a new refetchInterval in console/ fails here until sweep.mjs lists it."""
import json
from pathlib import Path
import re
import shutil
import subprocess
import unittest

from e2e.core import config

CONSOLE = config.REPO / 'console'
SHARED = config.REPO / 'packages/ui'
BROWSER = config.REPO / 'e2e' / 'suites' / 'golden' / 'browser'
SWEEP = BROWSER / 'sweep.mjs'
NODE = shutil.which('node')


def node(expression):
    code = f'import * as s from {json.dumps(SWEEP.as_uri())};\nconsole.log(JSON.stringify({expression}))'
    done = subprocess.run([NODE, '--input-type=module', '-e', code], capture_output=True, text=True, timeout=60)
    assert done.returncode == 0, done.stderr
    return json.loads(done.stdout)


TAB_LISTS = {'networkTabs': '/network', 'environmentTabs': '/environment', 'machineTabs': '/machines/<machine>'}


def tab_slugs(text):
    """The tab slugs of sections.ts by the page they belong to. A tab list this file does not know fails here, not as machine tabs."""
    lists = dict(re.findall(r'const (\w+Tabs)\b[^=]*=\s*\[(.*?)\n\]', text, re.S))
    assert lists.keys() <= TAB_LISTS.keys(), f'sections.ts has a new tab list: add it to TAB_LISTS ({sorted(lists)})'
    return {base: re.findall(r'\bslug:\s*"([^"]*)"', lists.get(name, '')) for name, base in TAB_LISTS.items()}


def section_routes(text):
    """The sidebar hrefs and the tabs of console/lib/sections.ts, as the console paths they open."""
    hrefs = re.findall(r'href:\s*"(/[^"]*)"', text)
    return set(hrefs) | {base + ('/' + tab if tab else '') for base, tabs in tab_slugs(text).items() for tab in tabs}


def app_routes(root):
    """Every page under console/app as its URL, route groups dropped: /machines/[machineId]/[tab]."""
    found = set()
    for page in root.rglob('page.tsx'):
        parts = [p for p in page.parent.relative_to(root).parts if not (p.startswith('(') and p.endswith(')'))]
        found.add('/' + '/'.join(parts))
    return found


def source_of(name):
    """A console source by its path: the console's own file, else the one it shares (packages/ui, imported as @/…)."""
    return next(root / name for root in (CONSOLE, SHARED) if (root / name).is_file())


def refetch_files():
    """console source files that poll: path as the console imports it -> their refetchInterval lines (`false` turns a poll off)."""
    found = {}
    for root, path in [(root, path) for root in (CONSOLE, SHARED) for part in ('lib', 'components') for path in root.glob(part + '/**/*.ts*')]:
        if path.name.endswith(('.test.ts', '.test.tsx')) or 'node_modules' in path.parts:
            continue
        lines = [line for line in path.read_text(encoding='utf-8').splitlines() if re.search(r'refetchInterval:(?!\s*false\b)|window\.setInterval|\bsetInterval\(', line)]
        if lines:
            found[str(path.relative_to(root))] = lines
    return found


def not_real_pages(routes, pages, sections, restored):
    """Routes that are no console page. A restored route (Access, Recipes) is exempt while console/app lacks its page and
    sections.ts does not link it yet: the sweep then stays valid on a console from before the restore."""
    pages = {re.sub(r'\[[^/]+\]', '*', route) for route in pages}
    slugs = tab_slugs(sections)['/machines/<machine>']
    bad = []
    for route in routes:
        shaped = re.sub(r'<machine>', '*', route).split('?')[0]  # a tab kept in the query is its page's
        tab = re.fullmatch(r'/machines/\*/([^/]+)', shaped)
        if shaped in pages or (tab and tab.group(1) in slugs):
            continue
        if route in restored and f'"{route}"' not in sections:
            continue
        bad.append(route)
    return bad


@unittest.skipUnless(NODE, 'no node on this host')
class Routes(unittest.TestCase):
    def test_every_section_and_machine_tab_is_swept(self):
        routes = set(node('s.ROUTES'))
        text = (CONSOLE / 'lib' / 'sections.ts').read_text(encoding='utf-8')
        want = section_routes(text)
        self.assertGreaterEqual(len(want), 20, want)  # the parse found the sections
        self.assertEqual(sorted(want - routes), [], 'sections.ts has routes the sweep lacks: add them to ROUTES in sweep.mjs')

    def test_network_tabs_are_pages_of_network(self):
        text = (CONSOLE / 'lib' / 'sections.ts').read_text(encoding='utf-8')
        self.assertEqual(tab_slugs(text)['/network'], ['domains', 'regions'])
        self.assertTrue({'/network', '/network/domains', '/network/regions'} <= section_routes(text))
        self.assertEqual(not_real_pages(['/machines/<machine>/regions'], set(), text, []), ['/machines/<machine>/regions'])

    def test_a_new_section_route_would_fail(self):
        text = (CONSOLE / 'lib' / 'sections.ts').read_text(encoding='utf-8')
        grown = text.replace('billing: {', 'invoices: { href: "/invoices", title: "Invoices" },\n  billing: {', 1)
        self.assertIn('/invoices', section_routes(grown) - set(node('s.ROUTES')))

    def test_every_console_page_is_swept_or_has_a_reason(self):
        routes = set(node('s.ROUTES'))
        listed = {route.replace('<machine>', '[machineId]') for route in routes} | set(node('s.NOT_SWEPT'))
        missing = sorted(app_routes(CONSOLE / 'app') - listed)
        self.assertEqual(missing, [], 'console/app pages in neither ROUTES nor NOT_SWEPT of sweep.mjs')
        for reason in node('s.NOT_SWEPT').values():
            self.assertTrue(reason.strip())

    def test_the_routes_are_real_pages(self):
        sections = (CONSOLE / 'lib' / 'sections.ts').read_text(encoding='utf-8')
        self.assertEqual(not_real_pages(node('s.ROUTES'), app_routes(CONSOLE / 'app'), sections, node('s.RESTORED')), [])

    def test_a_restored_route_is_only_demanded_once_the_console_has_it(self):
        routes, restored = node('s.ROUTES'), node('s.RESTORED')
        self.assertEqual(sorted(restored), ['/access', '/recipes'])
        self.assertTrue(set(restored) <= set(routes))
        slugs = 'slug: ""'
        before, after = {'/', '/terminals'}, {'/', '/terminals', '/access', '/recipes'}
        self.assertEqual(not_real_pages(['/terminals', '/access', '/recipes'], before, slugs, restored), [])
        self.assertEqual(not_real_pages(['/terminals', '/access', '/recipes'], after, slugs, restored), [])
        # sections.ts already links the page but console/app lacks it: that is broken, not "before"
        linked = 'href: "/access"'
        self.assertEqual(not_real_pages(['/access'], before, linked, restored), ['/access'])
        # a route that is not restored never gets the pass
        self.assertEqual(not_real_pages(['/terminals', '/nope'], before, slugs, restored), ['/nope'])

    def test_a_restored_section_missing_from_routes_would_fail(self):
        routes = set(node('s.ROUTES')) - set(node('s.RESTORED'))
        grown = 'access: { href: "/access", title: "Access" }, recipes: { href: "/recipes", title: "Recipes" }'
        self.assertEqual(sorted(section_routes(grown) - routes), ['/access', '/recipes'])


@unittest.skipUnless(NODE, 'no node on this host')
class Reauth(unittest.TestCase):
    """/account/delete sends an old sign-in to the hosted sign-in on purpose: the sweep counts that as loaded (G-19 2026-12-03)."""
    def test_reauth_routes_are_swept_routes(self):
        self.assertEqual(set(node('s.REAUTH')) - set(node('s.ROUTES')), set())
        self.assertIn('/account/delete', node('s.REAUTH'))

    @unittest.skipUnless(NODE, 'no node on this host')
    def test_a_page_sent_to_sign_in_loads_only_when_the_route_may_reauth(self):
        code = f'''import {{ open }} from {json.dumps((BROWSER / 'pages.mjs').as_uri())}
let url = "https://app.example.test/account/delete"
const page = {{
  goto: async () => (setTimeout(() => (url = "https://auth.example.test/sign-in"), 200), {{ status: () => 200 }}),
  url: () => url,
  locator: (selector) => ({{ innerText: async () => "", count: async () => (/email/.test(selector) ? 1 : 0), last: () => ({{ innerText: async () => "" }}) }}),
}}
const h = {{ origin: "https://app.example.test" }}
const out = {{}}
for (const reauth of [true, false]) {{
  url = "https://app.example.test/account/delete"
  out[reauth] = await open(h, page, "/account/delete", {{ reauth, timeout: 3000 }}).then((text) => "loaded:" + text, (error) => error.message.slice(0, 200))
}}
console.log(JSON.stringify(out))'''
        done = subprocess.run([NODE, '--input-type=module', '-e', code], capture_output=True, text=True, timeout=60)
        self.assertEqual(done.returncode, 0, done.stderr)
        got = json.loads(done.stdout)
        self.assertEqual(got['true'], 'loaded:')
        self.assertIn('the page finishes loading', got['false'])


@unittest.skipUnless(NODE, 'no node on this host')  # sweep.mjs's tables are read by running it
class Polls(unittest.TestCase):
    def test_every_polling_file_of_the_console_is_in_the_table(self):
        listed = {poll['source'] for poll in node('s.POLLS')} | set(node('s.NOT_HTTP'))
        self.assertEqual(sorted(set(refetch_files()) - listed), [], 'console files that poll but are in neither POLLS nor NOT_HTTP of sweep.mjs')
        self.assertEqual(sorted(listed - set(refetch_files())), [], 'sweep.mjs names a file with no poll')

    def test_each_table_interval_is_in_its_source(self):
        constants = {'terminalRefreshMs': 60000}  # intervals the source names, not spells
        for poll in node('s.POLLS'):
            text = source_of(poll['source']).read_text(encoding='utf-8')
            wanted = poll['every'] * 1000
            numbers = {int(n.replace('_', '')) for n in re.findall(r'\b(\d[\d_]*)\b', text)}
            by_name = any(name in text and value == wanted for name, value in constants.items())
            self.assertTrue(wanted in numbers or by_name, f"{poll['source']} has no interval of {wanted} ms for {poll['path']}")

    def test_every_poll_page_is_a_swept_route_or_a_known_unswept_page(self):
        known = set(node('s.ROUTES')) | set(node('s.NOT_SWEPT'))
        for poll in node('s.POLLS'):
            pages = poll['pages']
            for page in ([] if pages == 'all' else pages):
                self.assertIn(page, known, poll)


@unittest.skipUnless(NODE, 'no node on this host')
class Judgement(unittest.TestCase):
    def judge(self, counted, route='/', seconds=40):
        return node(f'(s.judgeIdle({json.dumps(counted)}, {json.dumps(route)}, {seconds}))')

    def test_the_documented_poll_passes(self):
        self.assertEqual(self.judge([['/api/v1/machines', 14]], seconds=40), [])

    def test_a_loop_on_any_endpoint_fails(self):
        problems = self.judge([['/api/v1/machines', 14], ['/api/v1/me', 25]], seconds=40)
        self.assertTrue(any('/api/v1/me was requested 25 times' in problem for problem in problems), problems)
        self.assertFalse(any('/api/v1/machines' in problem for problem in problems), problems)

    def test_a_poll_faster_than_documented_fails_though_below_the_shared_limit(self):
        self.assertTrue(self.judge([['/api/v1/machines', 40]], seconds=40))

    def test_a_held_request_is_asked_again_only_when_it_ends(self):
        self.assertEqual(self.judge([['/api/v1/machines/events', 3]], seconds=40), [])
        self.assertTrue(self.judge([['/api/v1/machines/events', 12]], seconds=40))

    def test_per_id_paths_add_up_by_shape(self):
        problems = self.judge([[f'/api/v1/machines/{i}{i}{i}{i}', 2] for i in range(1, 4)], seconds=40)
        self.assertTrue(problems and ':id' in problems[0], problems)


class Driver(unittest.TestCase):
    def test_the_driver_sweeps_with_the_shared_judgement_and_checks_errors(self):
        text = (BROWSER / 'g19_pages.mjs').read_text(encoding='utf-8')
        for needle in ('ROUTES', 'judgeIdle', 'IDLE_SECONDS', 'pageerror', 'status() >= 500', 'open(h, swept, path', 'reauth: REAUTH.includes(route)'):
            self.assertIn(needle, text)
        self.assertIn('judgePolling', (BROWSER / 'sweep.mjs').read_text(encoding='utf-8'))
        self.assertIn('Something went wrong', (BROWSER / 'pages.mjs').read_text(encoding='utf-8'))  # the error boundary text open() rejects

    @unittest.skipUnless(NODE, 'no node on this host')
    def test_the_scripts_are_valid_javascript(self):
        for name in ('g19_pages.mjs', 'sweep.mjs'):
            done = subprocess.run([NODE, '--check', str(BROWSER / name)], capture_output=True, text=True)
            self.assertEqual(done.returncode, 0, done.stderr)


if __name__ == '__main__':
    unittest.main()
