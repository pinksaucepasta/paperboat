#!/usr/bin/env python3
"""F11-04 the team policy chooses a machine's config repository, on one paired machine.

Runs ON the paired machine: `python3 config_team_rule.py TEAM`. The account must administer TEAM. The machine is shared
into the team, a local bare repository is connected for the team and the team's policy gets a config_sync rule naming it
(no other allowed), and all but the team's connection is put back at the end: only the console removes that, and every
run with the same path uses the same one. The rule covers machine:*, so it also reaches the team's other shared machines while the check runs.

Checks (one PASS/FAIL line each, JSON summary at the end):
  F11-04 team-rule-save      the machine is shared and the policy saved with the rule
  F11-04 team-rule-apply     `pb config sync apply` takes the rule's repository
  F11-04 team-rule-refusal   choosing another with --repository is refused
  F11-04 team-rule-restore   the policy, the share and the repositories are back
"""
import hashlib
import json
import re
import shutil
import sys
import time
import zlib
from pathlib import Path

import winhost
from config_sync_lifecycle import api_token_request

PB = winhost.pb_path() if winhost.device() else 'pb'  # pb from PATH on the machine itself
STRING = r'("(?:\\.|[^"\\])*")'
results = {}


def pb(*args, stdin=None):
    return winhost.pb_text(PB, list(args), input=stdin, timeout=180)


def done(*args, stdin=None):
    out = pb(*args, stdin=stdin)
    assert out.returncode == 0, 'pb %s: %s' % (' '.join(args), (out.stdout + out.stderr)[-300:])
    return out.stdout


def check(name, action):
    try:
        results[name] = {'ok': True, 'detail': action()}
        print('PASS', name, '-', results[name]['detail'])
    except Exception as error:  # noqa: BLE001
        results[name] = {'ok': False, 'detail': '%s: %s' % (type(error).__name__, error)}
        print('FAIL', name, '-', results[name]['detail'])


def bare_files(content):
    """A bare repository with one commit, as its files: neither the machine nor its container needs Git."""
    files = {}

    def put(kind, body):
        data = b'%s %d\0' % (kind, len(body)) + body
        sha = hashlib.sha1(data).hexdigest()
        files['objects/%s/%s' % (sha[:2], sha[2:])] = zlib.compress(data)
        return sha

    blob = put(b'blob', content.encode())
    tree = put(b'tree', b'100644 value.txt\0' + bytes.fromhex(blob))
    who = b'pb <pb@example.test> 0 +0000'
    commit = put(b'commit', b'tree %s\nauthor %s\ncommitter %s\n\nseed\n' % (tree.encode(), who, who))
    files['HEAD'] = b'ref: refs/heads/main\n'
    files['config'] = b'[core]\n\trepositoryformatversion = 0\n\tbare = true\n'
    files['refs/heads/main'] = (commit + '\n').encode()
    return files


def with_rule(policy, repository):
    """The policy file with a first config_sync rule that locks every machine to the repository of that name."""
    plain = re.sub(STRING + r'|//[^\n]*|/\*.*?\*/', lambda m: m[1] or '', policy, flags=re.S)
    plain = re.sub(STRING + r'|,(?=\s*[\]}])', lambda m: m[1] or '', plain)
    document = json.loads(plain.strip() or '{}')
    rule = {'dst': ['machine:*'], 'repository': repository, 'allow_other_repository': False}
    document['config_sync'] = [rule] + document.get('config_sync', [])
    return json.dumps(document, indent=2) + '\n'


def main():
    from install_lifecycle import registration
    team = sys.argv[1]
    machine = registration()['machine_id']
    device = winhost.device()
    root = (device.runtime_dir() if device else Path.home() / '.cache') / ('pb-team-rule-%d' % time.time())
    # The team's repository keeps its address, so another run connects the same one again.
    repositories = {'rule': root.parent / 'pb-team-rule' / 'rule.git', 'other': root / 'other.git'}
    chosen = 'pb-team-rule-' + hashlib.sha256(str(repositories['rule']).encode()).hexdigest()[:8]
    other = root.name + '-other'
    written, state = [], {}

    def save():
        for name, repository in repositories.items():
            for relative, data in bare_files(name + '\n').items():
                path = repository
                for part in relative.split('/'):
                    path = path / part
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(data)
                written.append(path)
            (repository / 'refs' / 'tags').mkdir(parents=True, exist_ok=True)
        done('team', 'machine', 'share', team, machine)
        state['shared'] = True
        done('config', 'repository', 'connect', str(repositories['rule']), '--name', chosen, '--workspace', team)
        state['policy'] = done('policy', 'get', '--workspace', team)
        done('policy', 'set', '-', '--yes', '--workspace', team, stdin=with_rule(state['policy'], chosen))
        return 'shared and saved'
    check('F11-04 team-rule-save', save)

    def apply():
        out = done('config', 'sync', 'apply', '--yes')
        wanted = 'Repository: %s (chosen by the policy of team %s rule for machine:*)' % (chosen, team)
        assert wanted in out, out[-400:]
        return 'the rule\'s repository, no other offered'
    check('F11-04 team-rule-apply', apply)

    def refusal():
        done('config', 'repository', 'connect', str(repositories['other']), '--name', other)
        out = pb('config', 'sync', 'apply', '--repository', other, '--yes')
        said = out.stdout + out.stderr
        assert out.returncode != 0, 'another repository was applied'
        assert 'repository_not_allowed' in said or "chooses this machine's config repository" in said, said[-400:]
        return 'another repository refused'
    check('F11-04 team-rule-refusal', refusal)

    def restore():
        failed = []

        def attempt(what, action):
            try:
                action()
            except Exception as error:  # noqa: BLE001 every step is tried
                failed.append('%s: %s' % (what, error))

        if 'policy' in state:
            attempt('policy', lambda: done('policy', 'set', '-', '--yes', '--workspace', team, stdin=state['policy']))
        pb('config', 'unassign', machine, '--yes')  # nothing to unassign when apply failed
        if state.get('shared'):
            attempt('unshare', lambda: done('team', 'machine', 'unshare', team, machine))
        listed = json.loads(done('config', 'repository', 'list', '--json'))
        ours = {str(repository) for repository in repositories.values()}
        for item in listed.get('data', listed)['repositories']:
            if item.get('external_ref') in ours:
                attempt('repository', lambda item=item: api_token_request('/v1/config-repositories/' + item['id'], 'DELETE'))
        if device:
            # shortcut: the emptied directories stay in the device's runtime directory, remove them if they pile up.
            for path in written:
                path.unlink()
        else:
            shutil.rmtree(root, ignore_errors=True)
            shutil.rmtree(repositories['rule'].parent, ignore_errors=True)
        assert not failed, '; '.join(failed)
        return 'put back'
    check('F11-04 team-rule-restore', restore)

    print(json.dumps(results))
    sys.exit(0 if all(r['ok'] for r in results.values()) else 1)


if __name__ == '__main__':
    main()
