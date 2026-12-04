#!/usr/bin/env python3
"""Exercise machine rename, availability and turning services off by policy, restoring the original settings."""
import argparse
import json
import sys
import time
import uuid

import winhost
from install_lifecycle import registration
from pairing_lifecycle import check_machine_revoked, confirmed_command, denied_exec, invoke

COMMAND_TIMEOUT = 45
POLICY_APPLY_TIMEOUT = 30


def restore_all(primary, *actions):
    errors = []
    for action in actions:
        try:
            action()
        except Exception as error:
            errors.append(error)
    if errors:
        reason = '; '.join(str(error) for error in errors)
        if primary is not None:
            reason = str(primary) + '; restoration also failed: ' + reason
        raise RuntimeError(reason) from (primary or errors[0])


def machine(pb, machine_id, timeout=COMMAND_TIMEOUT):
    catalog = invoke(pb, '--workspace', 'personal', 'machine', 'list', '--all', '--json', timeout=timeout)  # the default page is 50
    return next(item for item in catalog['machines'] if item['id'] == machine_id)


def rename(pb, original):
    machine_id, alias = original['id'], original['alias']
    temporary = 'smoke-' + uuid.uuid4().hex[:12]
    try:
        result = invoke(pb, 'machine', 'rename', machine_id, temporary, '--json')
        if result['outcome'] != 'renamed' or result['machine']['alias'] != temporary:
            raise RuntimeError('rename receipt did not identify the new alias')
        if machine(pb, machine_id)['alias'] != temporary:
            raise RuntimeError('machine list did not publish the renamed alias')
        invoke(pb, 'exec', temporary, '--', *winhost.true_argv(), raw=True, timeout=COMMAND_TIMEOUT)
        status = invoke(pb, 'status', temporary, '--json')
        if len(status['machines']) != 1 or status['machines'][0]['id'] != machine_id:
            raise RuntimeError('status did not resolve the renamed machine')
    finally:
        restore_all(sys.exc_info()[1],
                    lambda: invoke(pb, 'machine', 'rename', machine_id, alias, '--json'))


def wait_policy(pb, machine_id, kind, version, expected):
    deadline = time.monotonic() + POLICY_APPLY_TIMEOUT
    while time.monotonic() < deadline:
        policy = machine(pb, machine_id, max(1, deadline - time.monotonic()))[kind]
        if policy['status'] == 'applied' and policy['observed_version'] == version and policy['observed_mode'] == expected:
            return
        if policy['status'] == 'error':
            raise RuntimeError(kind + ' rejected by runtime: ' + str(policy.get('error_code')))
        time.sleep(1)
    raise RuntimeError(kind + ' was not applied within ' + str(POLICY_APPLY_TIMEOUT) + ' seconds')


def availability(pb, machine_id, mode):
    args = ['machine', 'availability', machine_id, '--mode', mode.replace('_', '-')]
    if mode == 'keep_awake':
        result = confirmed_command(pb, *args, timeout=COMMAND_TIMEOUT)
    else:
        result = invoke(pb, *args, '--json', timeout=COMMAND_TIMEOUT)
    policy = result['availability']
    wait_policy(pb, machine_id, 'availability', policy['desired_version'], mode)


# A service is turned off on a machine by a deny rule in its owner's personal policy (src "*", dst the machine); the
# deny beats the owner too. The deny is added to the saved policy and the saved version is restored afterwards.
SERVICES = {'terminal': ('terminal', 'exec'), 'managed_ssh': ('managed_ssh',), 'files': ('files',),
            'preview_tunnel': ('preview_manage', 'tunnel_manage', 'private_access')}


def saved_policy(pb):
    return invoke(pb, '--workspace', 'personal', 'policy', 'get', '--json', timeout=COMMAND_TIMEOUT)


def deny(pb, original, actions):
    saved = saved_policy(pb)
    try:
        document = json.loads(saved['policy'] or '{}')
    except ValueError:
        raise RuntimeError('the personal policy has comments; this check only edits a plain JSON policy') from None
    rule = {'src': ['*'], 'dst': ['machine:' + original['alias']], 'deny': list(actions), 'note': 'smoke ' + uuid.uuid4().hex[:8]}
    document['rules'] = document.get('rules', []) + [rule]
    invoke(pb, '--workspace', 'personal', 'policy', 'set', '-', '--yes', '--message', 'machine lifecycle smoke',
           input=json.dumps(document), raw=True, timeout=COMMAND_TIMEOUT)
    allowed = set(machine(pb, original['id'])['permissions'])
    if allowed & set(actions):
        raise RuntimeError('the owner still has %s after the deny was saved' % sorted(allowed & set(actions)))
    return saved['version']


def restore(pb, version):
    invoke(pb, '--workspace', 'personal', 'policy', 'restore', str(version), '--yes', '--message', 'machine lifecycle smoke restore',
           raw=True, timeout=COMMAND_TIMEOUT)


def settings(pb, original):
    availability_only(pb, original)
    invoke(pb, 'exec', original['alias'], '--', *winhost.true_argv(), raw=True, timeout=COMMAND_TIMEOUT)
    version = saved_policy(pb)['version']
    try:
        deny(pb, original, [action for actions in SERVICES.values() for action in actions])
        denied_exec(pb, original['alias'], {'transport_unavailable'})
    finally:
        restore_all(sys.exc_info()[1], lambda: restore(pb, version))
    invoke(pb, 'exec', original['alias'], '--', *winhost.true_argv(), raw=True, timeout=COMMAND_TIMEOUT)


def availability_only(pb, original):
    try:
        availability(pb, original['id'], 'keep_awake')
        availability(pb, original['id'], 'allow_sleep')
    finally:
        restore_all(sys.exc_info()[1],
                    lambda: availability(pb, original['id'], original['availability']['desired_mode']))


def individual_capabilities(pb, original):
    """Each service turned off on its own by a policy deny, then the saved policy restored."""
    invoke(pb, 'exec', original['alias'], '--json', '--', *winhost.true_argv(),
           raw=True, timeout=COMMAND_TIMEOUT)
    for name, actions in SERVICES.items():
        version = saved_policy(pb)['version']
        try:
            deny(pb, original, actions)
            if name == 'terminal':
                denied_exec(pb, original['alias'], {'transport_unavailable'})
        finally:
            restore_all(sys.exc_info()[1], lambda: restore(pb, version))
        if not set(actions) <= set(machine(pb, original['id'])['permissions']):
            raise RuntimeError('restoring the policy did not give the owner %s back' % name)
        print(json.dumps({'check': 'individual-capability', 'name': name,
                          'status': 'PASS', 'original_selection_restored': True}), flush=True)
    invoke(pb, 'exec', original['alias'], '--json', '--', *winhost.true_argv(),
           raw=True, timeout=COMMAND_TIMEOUT)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('check', choices=['rename', 'settings', 'availability', 'capabilities', 'revoke'])
    parser.add_argument('--machine-id')
    parser.add_argument('--expected-account')
    args = parser.parse_args()
    if args.check == 'revoke' and (not args.machine_id or not args.expected_account):
        parser.error('revoke requires --machine-id and --expected-account from the waiting target')
    pb, enrolled = winhost.pb_path(), registration()
    original = machine(pb, enrolled['machine_id'])
    if args.check == 'revoke':
        target = machine(pb, args.machine_id)
        if (target['id'] == enrolled['machine_id'] or not args.expected_account or
                target['owner_account'] != args.expected_account or
                enrolled['account_id'] != args.expected_account):
            raise RuntimeError('revoke controller requires another machine of the exact same account')
        invoke(pb, 'exec', target['id'], '--', 'true', raw=True, timeout=COMMAND_TIMEOUT)
        check_machine_revoked(pb, target['id'], perform=True)
    else:
        {'rename': rename, 'settings': settings,
         'availability': availability_only, 'capabilities': individual_capabilities}[args.check](pb, original)
    if registration() != enrolled:
        raise RuntimeError('machine command changed the protected enrollment')
    if machine(pb, enrolled['machine_id'])['alias'] != original['alias']:
        raise RuntimeError('original machine alias was not restored')
    print(json.dumps({'check': 'machine-' + args.check, 'status': 'PASS',
                      'enrollment_preserved': True, 'original_settings_restored': True}))


if __name__ == '__main__':
    main()
