"""The console's machine list keeps recipe machines under their own tab (?tab=recipes, data-machine-tab="recipes",
data-count) and the signed-in apps under theirs (?tab=apps): the lookup of a machine's row uses the tab of its kind, and
each extra tab is hidden while it has nothing and no search is on (L7, batch/l7-console 1fc5db713e)."""
import json
import shutil
import subprocess
import unittest

from e2e.core import config

BROWSER = config.REPO / 'e2e' / 'suites' / 'golden' / 'browser'
HELPERS = BROWSER / 'machinetabs.mjs'
ORIGIN = 'https://console.example.test'
NODE = unittest.skipUnless(shutil.which('node'), 'no node on this host')


def node(expression):
    code = f"import {{ judgeTabs, machineListUrl }} from {json.dumps(HELPERS.as_uri())}; console.log(JSON.stringify({expression}))"
    done = subprocess.run(['node', '--input-type=module', '-e', code], capture_output=True, text=True)
    assert done.returncode == 0, done.stderr
    return json.loads(done.stdout)


class Tabs(unittest.TestCase):
    @NODE
    def test_a_recipe_machine_is_looked_up_under_its_tab_a_direct_one_on_the_default(self):
        self.assertEqual(node(f'machineListUrl("{ORIGIN}", true)'), f'{ORIGIN}/?tab=recipes')
        self.assertEqual(node(f'machineListUrl("{ORIGIN}", false)'), f'{ORIGIN}/')

    @NODE
    def test_the_tab_is_hidden_with_none_and_no_search(self):
        self.assertEqual(node('judgeTabs([], {recipes: 0})'), [])
        shown = [{'tab': 'direct', 'count': '1'}, {'tab': 'recipes', 'count': '0'}]
        self.assertEqual(len(node(f'judgeTabs({json.dumps(shown)}, {{recipes: 0}})')), 1)

    @NODE
    def test_a_search_shows_both_tabs_with_count_zero(self):
        shown = [{'tab': 'direct', 'count': '0'}, {'tab': 'recipes', 'count': '0'}, {'tab': 'apps', 'count': '0'}]
        self.assertEqual(node(f'judgeTabs({json.dumps(shown)}, {{recipes: 0, filtered: true}})'), [])
        problems = node('judgeTabs([], {recipes: 0, filtered: true})')
        self.assertEqual(len(problems), 2, problems)

    @NODE
    def test_the_tab_counts_the_recipe_machines(self):
        tabs = [{'tab': 'direct', 'count': '1'}, {'tab': 'recipes', 'count': '2'}]
        self.assertEqual(node(f'judgeTabs({json.dumps(tabs)}, {{recipes: 2}})'), [])
        self.assertIn('counts 2, wanted 3', node(f'judgeTabs({json.dumps(tabs)}, {{recipes: 3}})')[0])
        self.assertIn('no Recipe machines tab', node('judgeTabs([], {recipes: 1})')[0])

    @NODE
    def test_an_app_alone_shows_the_apps_tab_and_not_the_recipe_tab(self):
        apps = [{'tab': 'direct', 'count': '1'}, {'tab': 'apps', 'count': '2'}]
        self.assertEqual(node(f'judgeTabs({json.dumps(apps)}, {{recipes: 0, apps: 2}})'), [])
        with_recipes = apps[:1] + [{'tab': 'recipes', 'count': '0'}] + apps[1:]
        self.assertIn('Recipe machines tab is shown', node(f'judgeTabs({json.dumps(with_recipes)}, {{recipes: 0, apps: 2}})')[0])
        self.assertIn('no Apps tab', node(f'judgeTabs({json.dumps(apps[:1])}, {{recipes: 0, apps: 2}})')[0])
        self.assertIn('Apps tab counts 2, wanted 3', node(f'judgeTabs({json.dumps(apps)}, {{recipes: 0, apps: 3}})')[0])
        self.assertEqual(len(node(f'judgeTabs({json.dumps(apps)}, {{recipes: 0}})')), 1)

    @NODE
    def test_recipe_machines_and_apps_each_show_their_own_count(self):
        both = [{'tab': 'direct', 'count': '1'}, {'tab': 'recipes', 'count': '2'}, {'tab': 'apps', 'count': '3'}]
        self.assertEqual(node(f'judgeTabs({json.dumps(both)}, {{recipes: 2, apps: 3}})'), [])
        problems = node(f'judgeTabs({json.dumps(both)}, {{recipes: 5, apps: 6}})')
        self.assertEqual(len(problems), 2, problems)

    @NODE
    def test_the_scripts_are_valid_javascript_and_use_the_helpers(self):
        for name in ('console_machine_tabs.mjs', 'console_machines.mjs', 'machinetabs.mjs'):
            done = subprocess.run(['node', '--check', str(BROWSER / name)], capture_output=True, text=True)
            self.assertEqual(done.returncode, 0, done.stderr)
        for name in ('console_machine_tabs.mjs', 'console_machines.mjs'):
            self.assertIn('machinetabs.mjs', (BROWSER / name).read_text(encoding='utf-8'), name)
