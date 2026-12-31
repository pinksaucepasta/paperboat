"""G-34: a machine paired from a recipe whose [config] is the account's PRIVATE GitHub config repository pulls it.

The account is the GitHub-connected fixture account (fixtures/github_fixture.py): a throwaway account cannot connect GitHub.
The creator machine signs in to it with a 1-day API token, makes a recipe whose [config] names the connected private
repository, and a fresh machine pairs from that recipe. A file pushed to the repository (git over HTTPS, plaintext as config
sync stores it) must land on the machine, `pb config status` must settle healthy, a second commit must arrive, and the
repository credential the server hands that machine must not read ANOTHER private repository of the same GitHub account."""
import json
import re

from e2e.core import config, platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import build, github_fixture as gh, smoke_g34
from e2e.suites.golden import common

SYNC_BOUND = 420  # pair + first pull (1 min worker poll) + review approval (30 s revalidation) + apply
PAIR_BOUND = 300
RECOVER_BOUND = 180  # choosing another repository wakes the machine at once: no worker poll, no fallback wait
SETTLE_SECONDS = 15  # the machine's last request is in the server log and its error in `config status`
QUIET_SECONDS = 60  # a machine told "gone" asks again only when the owner acts (P-09): nothing for a minute
CANDIDATE_BOUND = 180  # GitHub lists a new repository among the account's candidates
# P-09 (L1, batch/l1-recipes-vault): the CLI's text of the server's 409 repository_unreachable, and `pb config status`'s line
GONE_MESSAGE = ('The config repository is gone, or GitHub no longer gives Paperboat access to it. Reconnect GitHub in the '
                'console, or choose another repository with `pb config sync apply --repository <repository>`.')
GONE_STATUS_LINE = ('Reconnect GitHub in the console, or choose another repository with pb config sync apply '
                    '--repository.')
GONE_ACTIONS = ['reconnect_github', 'choose_repository']
TOKEN = re.compile(r'pbr_[a-z0-9]{10}_[a-z0-9]{52}')


def recipe_source(repository):
    return json.dumps({'config': {'repository': repository}}, indent=2) + '\n'


def listed_repository(repositories, name):
    """The connected, active GitHub repository whose short name is `name`, or None."""
    for item in repositories:
        short = str(item.get('display_name') or '').rsplit('/', 1)[-1]
        if item.get('provider') == 'github' and item.get('state') == 'active' and short == name:
            return item
    return None


def machine_state(status, alias):
    """The one environment of `config status` named `alias`, or {}."""
    mine = [item for item in (status or {}).get('environments') or [] if item.get('alias') == alias]
    return mine[0] if len(mine) == 1 else {}


def needs_review(state):
    return state.get('state') == 'pending' and state.get('error_code') == 'review_required'


def unreachable(state):
    return state.get('state') == 'error' and state.get('error_code') == 'repository_unreachable'


def machine_config(target):
    """(path, content) of the machine's config-sync file; the recipe applier leaves a leading `//` comment (HuJSON)."""
    located = common.payload(common.document(target.pb('config', 'sync', 'path', '--json', timeout=60).stdout))
    path = located.get('path') if isinstance(located, dict) else None
    if not (path and target.exists(path)):
        raise V.CheckFailed(f'no machine config file: {located}')
    return path, json.loads(re.sub(r'(?m)^\s*//.*$', '', target.read(path).decode()).strip() or '{}')


def machine_ids(t, creator, alias):
    listed = common.pb_json(t, creator, 'machine', 'list', '--all', '--json', timeout=90)
    ids = [item['id'] for item in (listed.get('machines') or []) if item.get('alias') == alias and item.get('id')]
    t.check(ids, f'machine {alias} is not in the account\'s machine list')
    return ids


@golden('G-34', title='recipe machine pulls the account\'s private GitHub config repository; its credential reads no other',
        platforms=(P.LINUX,),
        asserts=['the recipe\'s [config] applies on the machine on its own (no hand `pb config sync apply --yes`): '
                 '`pb config status` is healthy',
                 'a machine paired from a recipe whose [config] is the account\'s private GitHub repository gets the '
                 'repository\'s files on the machine',
                 '`pb config status` shows the machine healthy (synced) after the pull',
                 'a commit pushed to the repository afterwards arrives on the machine',
                 'the machine\'s requests for its repository credential are never answered 401 in the server log '
                 '(when the log is readable)',
                 'the repository credential the machine receives is read-only for the recipe\'s repository and cannot '
                 'read another private repository of the same GitHub account',
                 'a config repository that is deleted on GitHub (P-09): `pb config status` shows error repository_unreachable '
                 'within the sync bound, the server answers the machine 409 repository_unreachable with the console text, '
                 'nothing changes and the machine asks nothing more for a minute, and choosing another repository recovers it at once',
                 'recipe-lifecycle: recipe create, list, show, rotate and revoke with a confirmation (the token is shown once)',
                 'recipe-apply:container: one recipe file with every section (tags, reach, env, config, temporary tunnel, tunnel) is applied once after pairing and not again after a daemon restart',
                 'recipe-install:container: a malformed PB_RECIPE stops at once; the printed one-liner pairs with no prompt; a rerun is a no-op; tags at pairing; [reach] allow and refuse'],
        timeout=3600, needs=['account', 'devices:2', 'browser', 'github-fixture'],  # the recipe smoke makes its own throwaway account and containers (OWN row)
        breaks={'change-not-pushed': 'the second commit is never pushed to the repository',
                'other-repo-is-own': 'the credential is also asked to read the recipe\'s own repository as "the other one"'})
def run(t):
    name = config.github_config_repo()
    other = config.github_other_repo()
    creator = t.device('creator')
    target = t.device('target')
    with t.setup('the fixture repository and its other private repository'):
        repository = gh.Repository(t)
        t.note('github_fixture', f'{repository.slug} (other: {other})')
    from e2e.fixtures import browser
    host = browser.host_for(t)
    token_name = t.unique('g34tok')
    with t.setup('a short-lived API token of the fixture account'):
        api_token = gh.mint_token(t, host, token_name)
    with t.setup('install pb on the creator and sign it in with the token'):
        creator.install_build(build.manifest()).ok()
        done = creator.pb('login', '--api-token', '-', '--json', input=api_token + '\n', timeout=120)
        t.check(done.code == 0, f'pb login --api-token exit {done.code}: {done.stderr[-300:]}')
        t.check(api_token not in done.stdout + done.stderr, 'pb login printed the token')
    t.cleanup(lambda: creator.pb('api-token', 'revoke', token_name, '--workspace', 'personal', '--yes', timeout=60),
              f'api token {token_name}')

    alias = t.unique('g34m')
    with t.setup('install pb on the target'):
        target.install_build(build.manifest()).ok()

    with t.setup('the config repository is connected to the fixture account'):
        repositories = common.pb_json(t, creator, 'config', 'repository', 'list', '--json', timeout=90)
        item = listed_repository(repositories.get('repositories') or [], name)
        if item is None:
            raise V.SetupError(f'the fixture account has no active GitHub config repository named {name}: connect it '
                                      'once in the console (Config)')
        repository_id, repository_name = item['id'], item['display_name']

    tag = t.unique('g34')
    tracked = f'g34/{tag}.txt'
    first, second = f'first {tag}\n', f'second {tag}\n'
    t.cleanup(lambda: repository.remove(tracked, f'g34 cleanup {tag}'), f'{tracked} in the config repository')
    with t.setup('push the first file to the repository'):
        commit = repository.put(tracked, first, f'g34 {tag}: first')
        t.note('g34_first_commit', commit)

    recipe = t.unique('g34r')
    path = creator.path(creator.workdir, f'{recipe}.jsonc')
    with t.setup('create the recipe'):
        creator.write(path, recipe_source(name).encode())
        made = creator.pb('recipe', 'create', '-f', path, '--json', timeout=120)
        found = TOKEN.findall(made.stdout + made.stderr)
        for secret in found:
            t.secret(secret)
        t.check(made.code == 0 and found, f'pb recipe create exit {made.code}: {made.stderr[-300:]}')
        recipe_token = found[0]
    t.cleanup(lambda: revoke_recipe(creator, recipe), f'recipe {recipe}')

    with t.step('pair from the recipe'):
        paired = target.pb('pair', '--name', alias, '--json', input=None, env={'PB_RECIPE': recipe_token}, timeout=300)
        t.check(paired.code == 0, f'pb pair exit {paired.code}: {(paired.stdout + paired.stderr)[-400:]}')
        t.check(recipe_token not in paired.stdout + paired.stderr, 'pb pair printed the recipe token')
        target.name = alias

    def validate():
        value = common.pb_json(t, target, 'config', 'sync', 'validate', '--json', timeout=120)
        assert value.get('pull_repository_id') == repository_id, f'pull repository {value.get("pull_repository_id")}'
        return value

    with t.step('the recipe\'s config repository is the machine\'s pull-only assignment', independent=True):
        projection = t.wait_until(validate, PAIR_BOUND, 'the machine to pull the recipe\'s repository', interval=6)
        t.equal(projection.get('mode'), 'pull_only', 'config mode')

    home = target.sh('printf %s "$HOME"').ok().stdout.strip()
    landing = f'{home}/g34-{tag}.txt'

    def read():
        return target.read(landing).decode() if target.exists(landing) else None

    def status():
        return machine_state(common.pb_json(t, creator, 'config', 'status', '--json', timeout=90), alias)

    def settled(expected):
        """True when the file is `expected`; approves the pull revision the machine is waiting on (review is mandatory
        for a machine with a pull repository)."""
        if read() == expected:
            return True
        state = status()
        if needs_review(state):
            creator.pb('config', 'approve', alias, '--json', timeout=90)
        assert read() == expected, f'file {read()!r}, config state {state.get("state")} {state.get("error_code")}'
        return True

    def applied_on_its_own():
        """The recipe's [config] was applied by the machine itself (P-20: the daemon reruns `pb config sync apply` with
        --yes on confirmation_required): `config status` is healthy, or waits for the review it needs, with no error."""
        state = status()
        if needs_review(state):
            creator.pb('config', 'approve', alias, '--json', timeout=90)
        assert state.get('state') == 'healthy' or needs_review(state), \
            f'config state {state.get("state")} {state.get("error_code")}'
        return True

    # no `pb config sync apply --yes` here: it would hide a recipe [config] the daemon never applies (P-20)
    with t.step('the recipe\'s [config] applies on its own', independent=True):
        t.wait_until(applied_on_its_own, SYNC_BOUND, 'the recipe\'s config to apply without a hand apply', interval=6)

    with t.step('the repository\'s file lands on the machine', independent=True):
        machine_file, current = machine_config(target)
        current.update({'version': 1, 'enabled': True, 'mode': 'pull_only',
                        'pull': {'repository': repository_name}})
        current['paths'] = {tracked: {'local_path': landing, 'kind': 'file'}}
        target.write(machine_file, json.dumps(current).encode())
        # the recipe's [config] is applied above; this apply takes only the extra `paths` mapping of the hand edit
        common.pb_json(t, target, 'config', 'sync', 'apply', '--yes', '--json', timeout=180)
        t.wait_until(lambda: settled(first), SYNC_BOUND, 'the repository file to reach the machine', interval=6)

    with t.step('pb config status shows the machine synced', independent=True):
        def healthy():
            state = status()
            assert state.get('state') == 'healthy', f'state {state.get("state")} {state.get("error_code")}'
            return True
        t.wait_until(healthy, SYNC_BOUND, 'config status healthy', interval=6)

    with t.step('a commit pushed to the repository arrives', independent=True):
        if not t.broken('change-not-pushed'):
            commit = repository.put(tracked, second, f'g34 {tag}: second')
            t.note('g34_second_commit', commit)
        t.wait_until(lambda: settled(second), SYNC_BOUND, 'the pushed change to reach the machine', interval=6)

    with t.step('the credential the machine receives cannot read another private repository', independent=True):
        own_url = gh.https_url(repository.slug)
        other_url = gh.https_url(repository.slug if t.broken('other-repo-is-own') else other)
        output = target.sh(f'bash -s -- {repository_id} {own_url} {other_url} <<\'PBE2E\'\n{gh.GRANT_SCRIPT}\nPBE2E',
                           timeout=240).stdout
        try:
            result = gh.read_grant_result(output)
        except ValueError as problem:
            raise V.CheckFailed(f'{problem}: {t.redact(output[-300:])}')
        t.note('g34_grant', json.dumps({key: value for key, value in result.items()}))
        t.check('missing' not in result and 'grant_http' not in result and 'no_session' not in result
                and 'grant_empty' not in result, f'the machine could not obtain its repository grant: {result}')
        t.equal(result.get('own'), '0', 'the credential reads the recipe\'s own repository (exit code)')
        t.check(result.get('other') not in (None, '0'),
                f'the machine\'s credential READ another private repository of the account ({other}): {result}')
        t.equal(result.get('capability'), 'repository_contents_read', 'the grant capability')

    with t.step('the machine never polls POST /v1/config/credentials with a 401', independent=True):
        ids = machine_ids(t, creator, alias)
        count, problem = smoke_g34.credential_polls(t, ids)
        if problem:  # the read-only log tool is the controller's own; without it there is nothing to count
            t.log(f'401 count not checked: the server log was not readable: {t.redact(problem)}')
            t.note('g34_credential_401s_not_checked', t.redact(problem)[:300])
        else:
            t.note('g34_credential_401s', str(count))
            t.equal(count, 0, f'POST /v1/config/credentials answered 401 for {alias}')

    # P-09 last of the row's own steps: it points the machine at a throwaway repository, so nothing above may run after it
    with t.setup('a throwaway private repository connected to the account (P-09)'):
        gone = gone_fixture(t, creator, target, api_token, repository_name, gh.Throwaway(t, t.unique('e2e-p09')))
    with t.step('a deleted config repository is final, named, and recovered by choosing another', independent=True):
        repository_gone(t, creator, target, alias, api_token, repository_name, gone, status)

    # the recipe smoke checks make their own account and machines, so they run last: nothing after them needs this row's
    with t.setup('the recipe smoke checks run on the controller (their own throwaway account and machines)'):
        code, found, tail = smoke_g34.run(t)
        t.log(f'recipe_checks.py exit={code}\n{tail}')
    for check in smoke_g34.RECIPE_CHECKS:
        with t.step(f'recipe smoke {check} passes', independent=True):
            smoke_g34.outcome(found, check)


def revoke_recipe(creator, recipe):
    """Cleanup: revoke the recipe (removes its machines); the confirmation code comes with the first call."""
    first = creator.pb('recipe', 'revoke', recipe, '--json', timeout=90)
    step = common.payload(common.document(first.stdout or first.stderr))
    code = step.get('confirmation_token') or step.get('confirm') if isinstance(step, dict) else None
    if code:
        creator.pb('recipe', 'revoke', recipe, '--confirm', code, '--json', timeout=90)


class Gone:
    """The P-09 fixture: the throwaway repository's GitHub id and Paperboat id, and whether the machine points at it."""

    def __init__(self, throwaway):
        self.throwaway, self.github_id, self.repository_id, self.switched = throwaway, None, None, False


def point_machine_at(t, target, repository):
    """`pb config sync apply --yes` with the machine file's pull repository set to `repository` (a repository chosen
    in the machine file wins over `--repository`, which only bootstraps a machine that has none)."""
    path, current = machine_config(target)
    current['pull'] = {**(current.get('pull') or {}), 'repository': repository}
    target.write(path, json.dumps(current).encode())
    common.pb_json(t, target, 'config', 'sync', 'apply', '--yes', '--json', timeout=180)


def gone_fixture(t, creator, target, api_token, fixture, throwaway):
    """Makes the throwaway repository and connects it to the account. Cleanups (run last to first): the machine is put
    back on the fixture repository, the throwaway is disconnected, then deleted on GitHub: on any failure or timeout."""
    gone = Gone(throwaway)
    t.cleanup(throwaway.delete, f'throwaway repository {throwaway.slug}')
    gone.github_id = throwaway.create()
    t.note('p09_throwaway', throwaway.slug)

    def connected():
        return gh.connect_candidate(api_token, gone.github_id, throwaway.slug)

    gone.repository_id = t.wait_until(connected, CANDIDATE_BOUND, f'{throwaway.slug} among the account\'s candidates',
                                      interval=10, error=V.SetupError)
    t.cleanup(lambda: gh.disconnect_repository(api_token, gone.repository_id), f'{throwaway.slug} connected to the account')

    def restore():
        if gone.switched:
            point_machine_at(t, target, fixture)
            gone.switched = False

    t.cleanup(restore, 'the machine pulling the fixture repository again')
    return gone


def repository_gone(t, creator, target, alias, api_token, fixture, gone, status):
    """P-09: the repository the machine pulls is deleted on GitHub. The state is final (error repository_unreachable, no
    retry loop), the server's answer names the way out, and choosing another repository recovers the machine at once."""
    ids = machine_ids(t, creator, alias)
    gone.switched = True
    point_machine_at(t, target, gone.throwaway.slug)
    t.check(gone.throwaway.delete(), f'cannot delete the throwaway repository {gone.throwaway.slug}')

    def final():
        state = status()
        assert unreachable(state), f'config state {state.get("state")} {state.get("error_code")}'
        return state

    first = t.wait_until(final, SYNC_BOUND, 'config status error repository_unreachable', interval=6)
    t.equal(first.get('recovery_actions'), GONE_ACTIONS, 'the recovery actions of the unreachable state')
    t.pause(SETTLE_SECONDS, 'the machine\'s last request reaches the server log before the quiet minute is measured')
    answered, problem = smoke_g34.unreachable_answers(t, ids)
    if problem:  # the read-only log tool is the controller's own; without it there is nothing to count
        t.log(f'409 count not checked: the server log was not readable: {t.redact(problem)}')
        t.note('p09_409s_not_checked', t.redact(problem)[:300])
    else:
        t.check(answered >= 1, 'the server never answered the machine\'s repository-access request 409 repository_unreachable')
    t.pause(QUIET_SECONDS, 'a machine told the repository is gone does not retry (no loop)')
    later = status()
    t.equal({key: later.get(key) for key in ('state', 'error_code', 'recovery_actions')},
            {key: first.get(key) for key in ('state', 'error_code', 'recovery_actions')},
            'the unreachable state a minute later')
    if not problem:
        more, problem = smoke_g34.unreachable_answers(t, ids)
        if not problem:
            t.note('p09_409s', f'{answered} then {more}')
            t.equal(more, answered, 'the 409s answered to the machine during the quiet minute (a retry loop)')

    refused = target.pb('config', 'sync', 'validate', '--json', timeout=120)
    t.check(refused.code != 0, 'pb config sync validate passed against a deleted repository')
    t.check(GONE_MESSAGE in ' '.join((refused.stdout + refused.stderr).split()),
            f'pb config sync validate does not name the way out: {t.redact((refused.stdout + refused.stderr)[-500:])}')
    shown = creator.pb('config', 'status', timeout=90)
    t.check(GONE_STATUS_LINE in ' '.join(shown.stdout.split()), f'pb config status does not name the way out: {shown.stdout[-500:]}')

    point_machine_at(t, target, fixture)
    gone.switched = False

    def recovered():
        state = status()
        if needs_review(state):
            creator.pb('config', 'approve', alias, '--json', timeout=90)
        assert state.get('state') == 'healthy', f'config state {state.get("state")} {state.get("error_code")}'
        return True

    t.wait_until(recovered, RECOVER_BOUND, 'the machine healthy again on the fixture repository', interval=5)
