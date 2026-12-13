"""G-61: a teammate's offline machine gets a stored file later, byte-equal (F25-08).

When the destination is a teammate's machine and the team keeps files in its bucket (`pb team bucket set
--use-files`), the server decides the send is stored (server/internal/teaminbox/service.go routeTx): the sender
seals the file list, uploads ciphertext parts to the team bucket itself and exits with a stored receipt
(cli/cmd/pb/send_stored.go) - the recipient need not be online or hold a connection. The addressed machine,
once online, lists the pending request and approves it; the approving machine pulls the parts and writes the
file byte-equal (cli/cmd/pb/inbox_actions.go). The bucket here is the run's own S3 fixture store
(e2e/fixtures/s3_fixture.py, as G-57). Linux only.
"""
from pathlib import Path
from urllib.parse import urlsplit

from e2e.core import platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import netblock, s3_fixture, teams
from e2e.suites.golden import common, lifecycle

PENDING_BOUND = 150
ARRIVE_BOUND = 240


def pending_request(t, receiver, request_id):
    """The pending Inbox request with exactly this id (a stored send's names are sealed server-side)."""
    def probe():
        value = common.pb_json(t, receiver, 'inbox', 'requests', '--json', timeout=60)
        found = [request for request in value.get('requests') or []
                 if request.get('status') == 'pending' and request.get('request_id') == request_id]
        assert found, f'{len(value.get("requests") or [])} requests, none pending with this id'
        t.equal(len(found), 1, 'pending requests with this id')
        return found[0]
    return t.wait_until(probe, PENDING_BOUND, 'the stored pending Inbox request', interval=2)


def approve(t, receiver, request):
    value = common.pb_json(t, receiver, 'inbox', 'approve', request['request_id'], '--generation',
                           str(request['decision_generation']), '--json', timeout=60)
    t.equal(value.get('status'), 'approved', 'inbox approve status')


def configure_bucket(t, sender, team_id, store):
    """`pb team bucket set --use-files` on the owner's machine against this run's S3 fixture store."""
    access = Path(store.access_key_file).read_text().strip()
    secret = Path(store.secret_key_file).read_text().strip()
    t.secret(access)
    t.secret(secret)
    t.cleanup(lambda: sender.pb('team', 'bucket', 'remove', team_id, '--json', timeout=120).ok(),
              f'disconnect the team bucket of {team_id}')
    saved = common.pb_json(
        t, sender, 'team', 'bucket', 'set', team_id,
        '--endpoint', store.endpoint, '--bucket', store.bucket, '--region', 'us-east-1',
        '--access-key-id', access, '--path-style', '--use-files', '--secret-access-key-stdin', '--json',
        timeout=180, input=secret + '\n')
    t.equal(saved.get('bucket'), store.bucket, 'saved bucket')
    t.check(saved.get('use_files') is True, f'the saved bucket does not hold files: {saved!r}')


@golden('G-61', title='Offline teammate: a stored send waits encrypted in the team bucket and arrives byte-equal on accept',
        platforms=(P.LINUX,),
        asserts=['with the team bucket holding files (--use-files), a send to a teammate machine that is offline is '
                 'stored: the sender exits at once with a stored, pending receipt',
                 'nothing is written on the recipient machine before it accepts',
                 'once online, the recipient lists the pending request and approves it; the file lands in its Inbox '
                 'with the sent sha256 and the request is no longer pending'],
        timeout=1800, needs=['account:2', 'team', 'devices:2'],
        breaks={'bucket-unreachable': 'the team bucket fixture address is blocked on the sender while the stored send uploads'},
        proof_pending='not yet run live: on 2026-12-11 the pool had no host source and every claim timed out before a cell started; qualify in the stacked run')
def run(t):
    owner = t.account('owner')
    member = t.account('member')
    sender = t.machine(owner, 'sender')
    recipient = t.machine(member, 'recipient')
    with t.setup("both machines signed in; a paid team with the member; the recipient shared into it with files granted to the owner"):
        common.sign_in(t, sender, owner)
        common.sign_in(t, recipient, member)
        team = teams.create_with_member(t, owner, member)
        owner_id = common.pb_json(t, sender, 'auth', 'status', '--json')['account']['id']
        member_id = common.pb_json(t, recipient, 'auth', 'status', '--json')['account']['id']

        def generation():
            return str(common.pb_json(t, recipient, 'team', 'get', team.id, '--json', timeout=60)['generation'])
        common.pb_json(t, recipient, 'team', 'machine', 'share', team.id, recipient.machine_id, '--generation',
                       generation(), '--json', timeout=90)
        common.pb_json(t, recipient, 'team', 'machine', 'grant', team.id, recipient.machine_id, '--member', owner_id,
                       '--capability', 'files', '--generation', generation(), '--json', timeout=90)
        inbox = common.pb_json(t, recipient, 'inbox', 'path', '--json', timeout=60)['path']
    with t.setup('the team bucket holds files (--use-files) on this run\'s S3 fixture store'):
        store = s3_fixture.start(t)
        configure_bucket(t, sender, team.id, store)
    name = t.unique('stored') + '.bin'
    with t.setup('one file on the sender, then the recipient machine goes offline'):
        path = sender.path(sender.workdir, name)
        digest = common.random_file(sender, path, 1 << 20)
        recipient.go_offline()

    def send_stored():
        return common.pb_json(t, sender, '--workspace', team.id, 'send', path, '--to', recipient.machine_id,
                              '--json', timeout=300)

    with t.step('send to the offline teammate is stored: sender exits with a stored pending receipt'):
        if t.broken('bucket-unreachable'):
            fixture_host = urlsplit(store.endpoint).hostname
            addresses = netblock.resolve(sender, [fixture_host])
            keep = {address: why for address, why in netblock.needed([sender], netblock.protected_names()).items()
                    if 'ssh' in why or 'gateway' in why or 'controller' in why}
            refused = [address for address in addresses if address in keep]
            if refused:
                raise V.SetupError(f'the bucket address {refused} is also {keep[refused[0]]}: the sabotage may not cut it')
            with netblock.blocked(t, sender, addresses, 'sabotage: the team bucket is unreachable from the sender', ttl=600):
                receipt = send_stored()
        else:
            receipt = send_stored()
        t.check(receipt.get('stored') is True, f'the send was not stored: {receipt!r}')
        t.equal(receipt.get('status'), 'pending', 'stored send status')
        request_id = receipt['request_id']
        t.note('stored_request', request_id)

    with t.step('the recipient comes online, accepts, and the file arrives byte-equal', independent=True):
        recipient.come_online()
        lifecycle.wait_online(t, member, recipient.name)
        landed = recipient.path(inbox, name)
        t.check(not recipient.exists(landed), 'the stored file was written before the recipient accepted it')
        approve(t, recipient, pending_request(t, recipient, request_id))
        t.wait_until(lambda: recipient.exists(landed) and recipient.sha256(landed) == digest, ARRIVE_BOUND,
                     f'{name} in the Inbox with the sent sha256', interval=2)
        gone = common.pb_json(t, recipient, 'inbox', 'requests', '--json', timeout=60)
        t.check(not [r for r in gone.get('requests') or []
                     if r.get('request_id') == request_id and r.get('status') == 'pending'],
                'the stored request is still pending after delivery')
