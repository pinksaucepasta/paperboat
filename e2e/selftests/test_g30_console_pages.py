"""G-30's console-page sweep: check_console_pages passes an all-good console_pages result and fails one naming the
page that shows the error boundary, redirected to sign-in, answered 5xx or shows no header and no empty state;
NAV_HREFS in browser/console_pages.mjs stays in step with the sidebar hrefs of console/lib/sections.ts
(navigationGroups) and every one of them has a page under console/app."""
import re
import shutil
import subprocess
import unittest

from e2e.core import config
from e2e.core import verdict as V
from e2e.suites.golden import g30_activity as g30

CONSOLE = config.REPO / 'console'
DRIVER = config.REPO / 'e2e' / 'suites' / 'golden' / 'browser' / 'console_pages.mjs'
NODE = shutil.which('node')


class T:
    def check(self, condition, message):
        if not condition:
            raise V.CheckFailed(message)
        return condition


def page(href='/logs', **over):
    shown = {'href': href, 'path': href, 'status': 200, 'error_boundary': False, 'header': True,
             'empty': False, 'signed_out': False}
    shown.update(over)
    return shown


def nav_hrefs(text):
    """The sidebar hrefs of console/lib/sections.ts: navigationGroups resolved through its section definitions."""
    hrefs = dict(re.findall(r'(\w+):\s*\{\s*href:\s*"([^"]+)"', text))
    home = re.search(r'machinesSection[^=]*=\s*\{\s*href:\s*"([^"]+)"', text)
    if home:
        hrefs['machinesSection'] = home.group(1)
    groups = text[text.index('navigationGroups'):]
    return [hrefs['machinesSection'] if not name else hrefs[name]
            for name in re.findall(r'machinesSection|sections\.(\w+)', groups)]


def driver_hrefs():
    block = re.search(r'NAV_HREFS\s*=\s*\[(.*?)\]', DRIVER.read_text(encoding='utf-8'), re.S)
    assert block, 'NAV_HREFS not found in console_pages.mjs'
    return re.findall(r'"([^"]+)"', block.group(1))


def app_routes(root):
    """Every page under console/app as its URL, route groups dropped (as in test_g19_sweep)."""
    found = set()
    for page in root.rglob('page.tsx'):
        parts = [p for p in page.parent.relative_to(root).parts if not (p.startswith('(') and p.endswith(')'))]
        found.add('/' + '/'.join(parts))
    return found


class Judgement(unittest.TestCase):
    def test_all_good_passes(self):
        pages = [page('/'), page('/logs'), page('/files', header=False, empty=True)]
        self.assertEqual(g30.check_console_pages(T(), pages), 3)

    def test_a_crashed_page_fails_naming_the_page(self):
        with self.assertRaisesRegex(V.CheckFailed, r'/logs shows the error boundary'):
            g30.check_console_pages(T(), [page('/'), page(error_boundary=True)])

    def test_a_redirect_to_sign_in_fails_naming_the_page(self):
        with self.assertRaisesRegex(V.CheckFailed, r'/team redirected to sign-in'):
            g30.check_console_pages(T(), [page('/team', path='/login', signed_out=True, header=False)])

    def test_a_5xx_navigation_fails_naming_the_page(self):
        with self.assertRaisesRegex(V.CheckFailed, r'/billing answered HTTP 502'):
            g30.check_console_pages(T(), [page('/billing', status=502, header=False)])

    def test_a_page_with_neither_header_nor_empty_state_fails_naming_the_page(self):
        with self.assertRaisesRegex(V.CheckFailed, r'/usage shows neither its page header nor an empty state'):
            g30.check_console_pages(T(), [page('/usage', header=False, empty=False)])

    def test_no_pages_at_all_fails(self):
        with self.assertRaisesRegex(V.CheckFailed, 'checked no pages'):
            g30.check_console_pages(T(), [])


class NavList(unittest.TestCase):
    def test_the_driver_lists_every_sidebar_href_of_sections_ts(self):
        text = (CONSOLE / 'lib' / 'sections.ts').read_text(encoding='utf-8')
        want = nav_hrefs(text)
        self.assertGreaterEqual(len(want), 14, want)  # the parse found navigationGroups
        self.assertIn('/logs', want)
        self.assertEqual(sorted(set(want) - set(driver_hrefs())), [],
                         'sections.ts sidebar hrefs missing from NAV_HREFS in console_pages.mjs')
        self.assertEqual(sorted(set(driver_hrefs()) - set(want)), [],
                         'NAV_HREFS in console_pages.mjs names hrefs the sidebar does not link')

    def test_a_new_sidebar_href_would_fail(self):
        text = (CONSOLE / 'lib' / 'sections.ts').read_text(encoding='utf-8')
        grown = text.replace('logs: { href: "/logs"', 'invoices: { href: "/invoices", title: "Invoices", icon: CreditCardIcon, machineScoped: false },\n  logs: { href: "/logs"', 1)
        grown = grown.replace('sections.usage, sections.logs', 'sections.usage, sections.logs, sections.invoices', 1)
        self.assertIn('/invoices', nav_hrefs(grown))
        self.assertEqual(sorted(set(nav_hrefs(grown)) - set(driver_hrefs())), ['/invoices'])

    def test_every_listed_href_has_a_console_page(self):
        missing = sorted(set(driver_hrefs()) - app_routes(CONSOLE / 'app'))
        self.assertEqual(missing, [], 'NAV_HREFS entries with no page under console/app')


class Wiring(unittest.TestCase):
    def test_g30_visits_every_console_page_and_declares_it(self):
        source = (config.REPO / 'e2e' / 'suites' / 'golden' / 'g30_activity.py').read_text(encoding='utf-8')
        self.assertIn("session.run('console_pages'", source)
        self.assertIn("t.step('every console page loads')", source)
        self.assertIn('every top-level console page in the nav opens', source)

    def test_the_driver_judges_by_the_error_boundary_and_the_page_header(self):
        text = DRIVER.read_text(encoding='utf-8')
        for needle in ('NAV_HREFS', 'Something went wrong', 'data-slot="breadcrumb-page"', '[data-slot="empty"]',
                       'atSignIn', 'status'):
            self.assertIn(needle, text)

    @unittest.skipUnless(NODE, 'no node on this host')
    def test_the_driver_is_valid_javascript(self):
        done = subprocess.run([NODE, '--check', str(DRIVER)], capture_output=True, text=True)
        self.assertEqual(done.returncode, 0, done.stderr)


if __name__ == '__main__':
    unittest.main()
