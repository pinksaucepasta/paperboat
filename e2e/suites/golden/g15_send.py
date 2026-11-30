"""G-15: pb send delivers files byte for byte; a teammate's send waits in the Inbox, and accept, decline and
re-send behave. Sends between one account's own machines need no approval; a teammate's do by default."""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.suites.golden import common

PENDING_BOUND = 150
SIZES = {'large.bin': 8 << 20, 'λ船.txt': 16384, 'empty.bin': 0}


def inbox_path(t, machine):
    return common.pb_json(t, machine, 'inbox', 'path', '--json', timeout=60)['path']


def make(device, folder, name, size):
    path = device.path(folder, name)
    if size:
        return path, common.random_file(device, path, size)
    device.write(path, b'')
    return path, device.sha256(path)


def arrived(t, receiver, inbox, name, digest):
    path = receiver.path(inbox, name)
    t.wait_until(lambda: receiver.exists(path) and receiver.sha256(path) == digest, 120,
                 f'{name} in the Inbox with the sent sha256', interval=2)


def pending(t, receiver, name):
    """The one pending Inbox request that carries exactly `name`."""
    def probe():
        value = common.pb_json(t, receiver, 'inbox', 'requests', '--json', timeout=60)
        found = [request for request in value.get('requests') or []
                 if request.get('status') == 'pending' and [f.get('basename') for f in request.get('files', [])] == [name]]
        assert found, f'{len(value.get("requests") or [])} requests, none pending for {name}'
        t.equal(len(found), 1, f'pending requests for {name}')
        return found[0]
    return t.wait_until(probe, PENDING_BOUND, f'the pending Inbox request for {name}', interval=2)


def decide(t, receiver, action, request):
    value = common.pb_json(t, receiver, 'inbox', action, request['request_id'], '--generation',
                           str(request['decision_generation']), '--json', timeout=60)
    t.equal(value.get('status'), 'approved' if action == 'approve' else 'declined', f'inbox {action} status')


@golden('G-15', title='pb send: delivery with matching sha256; teammate accept, decline and re-send', platforms=P.HOSTS,
        asserts=["`pb send ./file --to <m>` between the account's own machines lands in the Inbox path, sha256 equal",
                 "a teammate's send is listed as pending by `pb inbox requests`; nothing is written before accept",
                 '`pb inbox approve` writes the file under the Inbox path with the same sha256 and the sender succeeds',
                 '`pb inbox decline` writes nothing and the sender is told it was declined',
                 're-sending the declined file lists exactly one new pending request, which can be accepted'],
        timeout=1500, needs=['account:2', 'team', 'devices:3'],
        breaks={'receiver-offline': 'the receiver is taken offline before the first send'})
def run(t):
    owner = t.account('owner')
    member = t.account('member')
    other = P.LINUX if t.platform in (P.MACOS, P.WINDOWS) else None
    own = t.machine(owner, 'own-sender', platform=other)
    teammate = t.machine(member, 'teammate', platform=other)
    with t.setup('pb login on both senders and a team with the member in it'):
        for machine, account in ((own, owner), (teammate, member)):
            common.sign_in(t, machine, account)
        from e2e.fixtures import teams
        team = teams.create_with_member(t, owner, member)
        member_id = common.pb_json(t, teammate, 'auth', 'status', '--json')['account']['id']
        folder = own.workdir
    receiver = t.machine(owner, 'receiver')  # last: on macOS it is the Mac
    with t.setup('pb login on the receiver'):
        common.sign_in(t, receiver, owner)
        inbox = inbox_path(t, receiver)

    if t.broken('receiver-offline'):
        receiver.go_offline()

    directions = [(own, receiver, inbox)]
    if t.platform in (P.MACOS, P.WINDOWS):
        directions.append((receiver, own, None))  # the platform as the sender too
    for sender, target, target_inbox in directions:
        with t.step(f'own-account send {sender.platform} -> {target.platform}', independent=True):
            prefix = t.unique('send')
            made = {f'{prefix}-{name}': make(sender, sender.workdir, f'{prefix}-{name}', size)
                    for name, size in SIZES.items()}
            receipt = common.pb_json(t, sender, 'send', *[path for path, _ in made.values()], '--to', target.name,
                                     '--json', timeout=240)
            t.equal(len(receipt.get('transfers') or []), len(made), 'transfer receipts')
            where = target_inbox or inbox_path(t, target)
            for name, (_, digest) in made.items():
                arrived(t, target, where, name, digest)

    with t.setup('share the receiver with the team, grant the member files, require approval'):
        def generation():
            return str(common.pb_json(t, receiver, 'team', 'get', team.id, '--json', timeout=60)['generation'])
        common.pb_json(t, receiver, 'team', 'machine', 'share', team.id, receiver.machine_id, '--generation',
                       generation(), '--json', timeout=90)
        common.pb_json(t, receiver, 'team', 'machine', 'grant', team.id, receiver.machine_id, '--member', member_id,
                       '--capability', 'files', '--generation', generation(), '--json', timeout=90)
        common.pb_json(t, receiver, 'inbox', 'policy', 'manual', '--json', timeout=60)

    def teammate_send(name):
        return teammate.spawn_pb('--workspace', team.id, 'send', teammate.path(teammate.workdir, name),
                                 '--to', receiver.machine_id, '--json')

    accepted, refused = t.unique('accept') + '.bin', t.unique('decline') + '.bin'
    with t.setup('two files on the teammate machine'):
        digests = {name: make(teammate, teammate.workdir, name, 1 << 20)[1] for name in (accepted, refused)}

    with t.step('teammate send waits for approval, then accept delivers it'):
        sending = teammate_send(accepted)
        request = pending(t, receiver, accepted)
        t.check(not receiver.exists(receiver.path(inbox, accepted)), 'the file was written before it was accepted')
        decide(t, receiver, 'approve', request)
        done = sending.wait(180)
        t.equal(done.code, 0, f'sender exit after accept ({done.stdout[-600:]})')
        arrived(t, receiver, inbox, accepted, digests[accepted])

    with t.step('decline writes nothing and tells the sender'):
        sending = teammate_send(refused)
        decide(t, receiver, 'decline', pending(t, receiver, refused))
        done = sending.wait(180)
        t.check(done.code != 0, 'the sender exited 0 although the file was declined')
        t.check('declined' in done.stdout.lower(), f'the sender is not told it was declined: {done.stdout[-600:]}')
        t.pause(10, 'a declined file must still be absent after the transfer window')
        t.check(not receiver.exists(receiver.path(inbox, refused)), 'a declined file was written')

    with t.step('re-send after decline lists one new request and can be accepted'):
        sending = teammate_send(refused)
        again = pending(t, receiver, refused)
        decide(t, receiver, 'approve', again)
        done = sending.wait(180)
        t.equal(done.code, 0, f'sender exit on re-send ({done.stdout[-600:]})')
        arrived(t, receiver, inbox, refused, digests[refused])
