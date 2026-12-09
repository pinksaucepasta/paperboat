"""L12 rig row (G-58, not part of the E2E lead's suite: tools/l12-offline-send-round.sh copies this file into a scratch
checkout of the build under test and runs it with `python3 -m e2e run --tests G-58`).

A teammate sends files to a team machine while that machine is offline, and the team has a files bucket
(`pb team bucket set --use-files`), so the send is STORED (server/internal/teaminbox/service.go Create). The recipient
comes online, approves, and the files arrive byte-identical with the right names. Then the rig proves the server never
held the plaintext names or hashes:
  - the team_inbox_requests row: manifest NULL, sealed_manifest set, file_count and total_bytes right;
  - no probe (the run's unique file-name prefix, every non-empty file's sha256; the empty file's too in the row itself)
    in the request row, in the recipient's pending-list JSON, in any inbox/stored/activity/audit/notification/mail table,
    or in the server logs of the run's window.
Every leak check is its own independent step, so one run lists every leak. Only counts are read from the database and the
logs; no content is printed or saved. Evidence: $L12_EVIDENCE_DIR (default ~/l12-rig/evidence)/<run>-<platform>.json."""
import hashlib
import json
import os
import re
import subprocess
import time
from pathlib import Path

from e2e.core import platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import s3_fixture, teams
from e2e.suites.golden import common
from e2e.suites.golden.g15_send import arrived, inbox_path, make

SQL_TOOL = Path.home() / 'bin' / 'pb-rehearsal-ro'
EVIDENCE = Path(os.environ.get('L12_EVIDENCE_DIR') or '~/l12-rig/evidence').expanduser()
PART = 8 << 20  # teambucket.MaxObjectBytes: a file above this (minus 28 bytes of GCM framing) has more than one part
SIZES = {'λ船.txt': 16384, 'empty.bin': 0, 'multi.bin': 2 * PART + 12345, 'plain.txt': 1000}
TABLES = r'(inbox|stored|transfer|activity|audit|notif|outbox|mail|event|diagnos|log|request|delivery)'
SCAN_LIMIT = 1200  # seconds for the whole table scan; a table not read in time is listed as NOT CHECKED


def sql(query, timeout=90):
    """One read-only query through the rehearsal tool (60 s statement timeout); its stdout, or CheckFailed."""
    if not SQL_TOOL.is_file():
        raise V.SetupError(f'{SQL_TOOL} is not on this controller')
    try:
        done = subprocess.run([str(SQL_TOOL), 'sql', '-c', query], capture_output=True, text=True, timeout=timeout,
                              check=False, stdin=subprocess.DEVNULL)
    except subprocess.TimeoutExpired:
        raise V.CheckFailed(f'the read-only SQL tool did not answer within {timeout}s') from None
    if done.returncode:
        raise V.CheckFailed(f'the read-only SQL tool exited {done.returncode}: {done.stderr[-300:]}')
    return done.stdout.strip()


def lit(text):
    return "'" + text.replace("'", "''") + "'"


def any_probe(column, probes):
    return ' or '.join(f'position({lit(p)} in {column}) > 0' for p in probes)


def leaked(text, probes):
    return [p for p in probes if p in text]


def pending_requests(t, machine):
    """(raw stdout, the pending requests) of `pb inbox requests --json` on the recipient."""
    result = machine.pb('inbox', 'requests', '--json', timeout=60)
    t.check(result.code == 0, f'pb inbox requests exit {result.code}: {(result.stdout + result.stderr)[-400:]}')
    value = common.document(result.stdout)
    data = common.payload(value) if isinstance(value, dict) else {}
    return result.stdout, [r for r in data.get('requests') or [] if r.get('status') == 'pending']


@golden('G-58', title='L12: a file sent to an offline machine is stored sealed; the server never holds names or hashes',
        platforms=P.HOSTS,
        asserts=['a teammate sends four files (unicode name, empty, three-part, small) to an offline team machine whose team '
                 'has a files bucket; the send is stored and the sender exits 0',
                 'team_inbox_requests: manifest NULL, sealed_manifest set, file_count 4, total_bytes the sum of the sizes',
                 'no plaintext name or sha256 in that row, in the recipient pending list, in any inbox/activity/audit/'
                 'notification/mail table or in the server logs of the window',
                 'the recipient comes online, approves, and the four files arrive with the sent names and sha256'],
        timeout=3000, needs=['account:2', 'team', 'devices:2'],
        breaks={'recipient-online': 'the recipient is never taken offline, so the send is not the offline round'})
def run(t):
    owner, member = t.account('owner'), t.account('member')
    other = P.LINUX if t.platform in (P.MACOS, P.WINDOWS) else None
    sender = t.machine(member, 'sender', platform=other)
    with t.setup('pb login on the teammate sender and a team with the member in it'):
        common.sign_in(t, sender, member)
        team = teams.create_with_member(t, owner, member)
        member_id = common.pb_json(t, sender, 'auth', 'status', '--json')['account']['id']
    receiver = t.machine(owner, 'receiver')  # last: on macOS and Windows it is the real host
    with t.setup('pb login on the receiver, its Inbox path'):
        common.sign_in(t, receiver, owner)
        inbox = inbox_path(t, receiver)
    with t.setup('the team files bucket (public S3 fixture), the receiver shared with the team, files granted to the member'):
        store = s3_fixture.start(t)
        access = Path(store.access_key_file).read_text().strip()
        secret = t.secret(Path(store.secret_key_file).read_text().strip())
        common.pb_json(t, receiver, 'team', 'bucket', 'set', '--endpoint', store.endpoint, '--bucket', store.bucket,
                       '--region', 'us-east-1', '--access-key-id', access, '--path-style', '--use-files',
                       '--secret-access-key-stdin', team.id, '--json', input=secret + '\n', timeout=180)
        t.cleanup(lambda: receiver.pb('team', 'bucket', 'remove', team.id, '--json', timeout=120),
                  f'disconnect the team bucket of {team.id}')

        def generation():
            return str(common.pb_json(t, receiver, 'team', 'get', team.id, '--json', timeout=60)['generation'])
        common.pb_json(t, receiver, 'team', 'machine', 'share', team.id, receiver.machine_id, '--generation',
                       generation(), '--json', timeout=90)
        common.pb_json(t, receiver, 'team', 'machine', 'grant', team.id, receiver.machine_id, '--member', member_id,
                       '--capability', 'files', '--generation', generation(), '--json', timeout=90)

    prefix = t.unique('l12')
    names = {f'{prefix}-{name}': size for name, size in SIZES.items()}
    with t.setup('the four files on the sender'):
        made = {name: make(sender, sender.workdir, name, size) for name, size in names.items()}
    hashes = {name: sha for name, (_, sha) in made.items()}
    empty = next(h for n, h in hashes.items() if names[n] == 0)
    probes = [prefix] + sorted({h for n, h in hashes.items() if names[n]})  # unique to this run: safe to scan anywhere
    row_probes = probes + [empty]  # the empty file's hash is everywhere in a database: only the request row is read for it
    since = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(time.time() - 120))
    evidence = {'platform': t.platform, 'prefix': prefix, 'receiver_machine': receiver.machine_id, 'team': team.id,
                'files': {n: {'size': names[n], 'sha256': hashes[n]} for n in names}, 'steps': {}}
    state = {}

    try:
        with t.step('the recipient is offline, the teammate sends four files, the send exits 0', independent=True):
            if not t.broken('recipient-online'):
                receiver.go_offline()
                t.wait_until(lambda: machine_state(sender, team.id, receiver.machine_id) in ('offline', None), 300,
                             'the server lists the receiver offline (or does not show its state to the team)', interval=10)
                t.pause(20, 'the server must have noticed the stop before the send, as a switched-off machine')
            sending = sender.spawn_pb('--workspace', team.id, 'send', *[path for path, _ in made.values()],
                                      '--to', receiver.machine_id, '--json')
            done = sending.wait(900)
            state['send_stdout'] = done.stdout
            t.equal(done.code, 0, f'sender exit ({done.stdout[-600:]})')
            evidence['steps']['send_exit'] = done.code

        with t.step('team_inbox_requests row: manifest NULL, sealed_manifest set, counts right', independent=True):
            row = json.loads(sql(ROW_QUERY.format(machine=lit(receiver.machine_id))) or '{}')
            evidence['steps']['request_row'] = row
            t.equal(row.get('rows'), 1, 'team_inbox_requests rows for the receiver')
            t.equal(row.get('manifest_null'), 1, 'rows whose plaintext manifest is NULL')
            t.equal(row.get('sealed_set'), 1, 'rows with a sealed_manifest')
            t.equal(row.get('file_count'), [len(names)], 'file_count')
            t.equal(row.get('total_bytes'), [sum(names.values())], 'total_bytes')

        with t.step('no plaintext name or hash in the request row (empty-file hash included)', independent=True):
            hit = json.loads(sql(TEXT_QUERY.format(table='team_inbox_requests', where=any_probe('to_jsonb(x)::text', row_probes),
                                                   machine=lit(receiver.machine_id))) or '{}')
            evidence['steps']['request_row_text_hits'] = hit
            t.equal(hit.get('hits'), 0, f'request rows carrying a plaintext name or hash: {hit}')

        with t.setup('the recipient comes online and lists the pending request'):
            receiver.come_online()
            raw, pending = t.wait_until(lambda: (lambda r: r if r[1] else None)(pending_requests(t, receiver)), 600,
                                        'the stored request is pending on the recipient', interval=5)
            state['pending'] = pending
        with t.step('the recipient pending list (server JSON) carries no plaintext name or hash', independent=True):
            found = leaked(raw, row_probes) + leaked(raw, [n for n in names])
            evidence['steps']['pending_json_leaks'] = len(found)
            t.check(not found, f'{len(found)} plaintext probes in the recipient pending list')

        with t.step('approve: the four files arrive with the sent names and sha256', independent=True):
            request = state['pending'][0]
            common.pb_json(t, receiver, 'inbox', 'approve', request['request_id'], '--generation',
                           str(request['decision_generation']), '--json', timeout=60)
            for name, (_, sha) in made.items():
                arrived(t, receiver, inbox, name, sha)
            evidence['steps']['arrived'] = sorted(names)

        scan_tables(t, evidence, probes)
        with t.step('server logs of the window carry no plaintext name or hash', independent=True):
            logs = subprocess.run([str(SQL_TOOL), 'server-logs', since], capture_output=True, text=True, timeout=600,
                                  check=False, stdin=subprocess.DEVNULL)
            t.check(logs.returncode == 0 and logs.stdout.strip(), f'server logs not read (exit {logs.returncode}): {logs.stderr[-200:]}')
            hit = leaked(logs.stdout, probes + list(names))
            evidence['steps']['server_log_bytes'] = len(logs.stdout)
            evidence['steps']['server_log_leaks'] = len(hit)
            t.check(not hit, f'{len(hit)} plaintext probes in {len(logs.stdout)} bytes of server logs since {since}')
    finally:
        EVIDENCE.mkdir(parents=True, exist_ok=True)
        path = EVIDENCE / f'{t.tag}-{t.platform}.json'
        path.write_text(json.dumps(evidence, indent=1, sort_keys=True, ensure_ascii=False))
        t.note('l12_evidence', str(path))


ROW_QUERY = """select jsonb_build_object('rows', count(*),
 'manifest_null', count(*) filter (where coalesce(jsonb_typeof(to_jsonb(r)->'manifest'), 'null') = 'null'),
 'sealed_set', count(*) filter (where jsonb_typeof(to_jsonb(r)->'sealed_manifest') = 'string'),
 'file_count', coalesce(jsonb_agg(to_jsonb(r)->'file_count'), '[]'::jsonb),
 'total_bytes', coalesce(jsonb_agg(to_jsonb(r)->'total_bytes'), '[]'::jsonb),
 'status', coalesce(jsonb_agg(r.status), '[]'::jsonb))::text
from paperboat.team_inbox_requests r where r.destination_machine_id = {machine}
 and r.created_at > now() - interval '3 hours'"""
TEXT_QUERY = """select jsonb_build_object('hits', count(*))::text from paperboat.{table} x
 where x.destination_machine_id = {machine} and ({where})"""


def machine_state(sender, team, machine_id):
    """The state the team lists for the machine, None when the list does not show it."""
    result = sender.pb('--workspace', team, 'machine', 'list', '--all', '--json', timeout=90)
    if result.code:
        return None
    try:
        items = (common.payload(common.document(result.stdout)) or {}).get('machines') or []
    except (ValueError, AttributeError):
        return None
    return next((m.get('state') for m in items if m.get('id') == machine_id), None)


def scan_tables(t, evidence, probes):
    """One independent step: no probe anywhere in the rows of the tables that can hold file metadata."""
    with t.step('no plaintext name or hash in any inbox/activity/audit/notification/mail/log table', independent=True):
        names = sql("select coalesce(string_agg(table_name, ' ' order by table_name), '') from information_schema.tables "
                    f"where table_schema = 'paperboat' and table_type = 'BASE TABLE' and table_name ~ {lit(TABLES)}").split()
        evidence['steps']['scanned_tables'] = names
        deadline = time.monotonic() + SCAN_LIMIT
        unread, hits = [], {}
        for table in names:
            if time.monotonic() > deadline:
                unread.append(table)
                continue
            try:
                count = int(sql(f'select count(*) from paperboat."{table}" x where {any_probe("to_jsonb(x)::text", probes)}'))
            except (V.CheckFailed, ValueError) as error:
                unread.append(f'{table} ({str(error)[:60]})')
                continue
            if count:
                hits[table] = count
        evidence['steps']['table_hits'] = hits
        evidence['steps']['tables_not_checked'] = unread
        t.check(not hits, f'plaintext probes in tables: {hits}')
        t.check(not unread, f'NOT CHECKED: {unread}')
