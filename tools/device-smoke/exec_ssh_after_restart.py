#!/usr/bin/env python3
"""exec (5 s) and ssh (10 s) to this machine itself and to a peer must work after a daemon restart.

Every leg (exec self, exec peer, ssh self, ssh peer) starts from its OWN cold daemon: `pb service restart` returns once the
daemon is back, then that leg's `pb exec` / `pb ssh` must print a product the REMOTE side computed (the arithmetic is in the
command's argument, never its text) within its limit, timed inside the machine that runs it. Every leg runs and all
failures are reported together: the Windows exec-to-self wedge and the Mac readiness flap after a restart both hid behind a
passing first command, and only the first leg of one restart is ever cold.

Limits: exec 5 s, ssh 10 s. Measured cold after a restart (p50/max, d0b4dc735): Linux 3.3/3.7 s, Windows 3.8/4.0 s, Mac
6.6/7.2 s; warm 1.4-2.1 s. ssh adds the key exchange and a login shell, so 5 s fits no OS for ssh and 10 s does.
Pool Macs share the image's SSH host keys: regenerate them before installing, or ssh legs fail on a host-key mismatch."""
import argparse
import datetime
import json
import os
import random
import subprocess
import tempfile
import time
import uuid

from collect import run_all
import daemon_diagnostics
from install_lifecycle import registration
from pairing_lifecycle import invoke
import windows_target
import winhost

DEADLINE = {'exec': 5.0, 'ssh': 10.0}  # seconds per leg, see the module docstring


def probe(binary, target, command='exec'):
    """(argv tail, expected stdout line): a sum no argument contains, computed by the remote shell. `pb ssh` joins its
    arguments with spaces for the remote login shell, so there the command is ONE argument (`sh -c a b` would run `a`)."""
    x, y = random.randint(1000, 9999), random.randint(1000, 9999)
    if windows_target.is_windows(binary, target):
        return ['cmd', '/c', 'set', '/a', '%d+%d' % (x, y)], str(x + y)
    if command == 'ssh':
        return ['echo $((%d+%d))' % (x, y)], str(x + y)
    return ['sh', '-c', 'echo $((%d+%d))' % (x, y)], str(x + y)


def verdict(elapsed, returncode, output, expected, deadline=DEADLINE['exec']):
    """PASS iff it succeeded in time and the remote-computed line is alone on a line of the output."""
    if elapsed > deadline:
        return False, 'took %.1fs, over the %.0fs deadline' % (elapsed, deadline)
    if returncode != 0:
        return False, 'exit %s' % returncode
    if expected not in output.replace('\r', '').split('\n'):
        return False, 'the remote answer %s was not in the output' % expected
    return True, ''


def attempt(binary, command, target, argv, expected, started, now=time.monotonic, deadline=None):
    """Retry `pb <command> <target> -- argv` until the deadline from `started`; the last failure names why."""
    deadline = deadline or DEADLINE[command]
    reason = 'no attempt'
    while True:
        remaining = deadline - (now() - started)
        if remaining <= 0:
            raise RuntimeError('%s %s: still failing %.0fs after the restart: %s' % (command, target, deadline, reason))
        try:
            result = winhost.run_pb(binary, [command, target, '--', *argv], max(1, remaining))
            ok, reason = verdict(now() - started, result.returncode, result.stdout.decode(errors='replace'), expected, deadline)
            if ok:
                return
            reason += ': ' + result.stderr.decode(errors='replace').strip()  # the whole stderr: a clipped tail hid why ssh failed
        except subprocess.TimeoutExpired as e:  # what pb printed before it was killed names where it waited
            reason = 'no answer within %.0fs: %s' % (remaining, (e.stderr or b'').decode(errors='replace').strip())
        time.sleep(0.25)


# What the machine itself logged during a failed leg, taken at once: the next leg restarts the daemon, and the next
# step of a caller may reboot the host. head -c 3000 of each diagnostics file is printed by the caller (e2e smoke_g47).
LEG_LOGS = (
    ('sshd', "sudo -n journalctl -u ssh -u sshd --since @%d --no-pager -o short-iso 2>&1 | tail -c 1200"),
    ('daemon', "sudo -n journalctl -u paperboatd.service --since @%d --no-pager -o short-iso 2>&1 | tail -c 1700"),
)


# terminal/redial_step: the dial's steps (carrier_dial, quic_handshake, admission_ack) with durations, for ssh and exec too
STALL_CATEGORIES = ('peer_stream', 'stream_open', 'peer_connect', 'transport', 'terminal', 'lifecycle')
STALL_FIELDS = ('step', 'state', 'duration_ms', 'component', 'cause', 'error_chain', 'source_file', 'source_line')


def daemon_events_since(since, paths=None, limit=60):
    """The daemon's own connection events since `since` (epoch seconds) as short lines: they name the dial step a stalled
    leg waited in, which no journal line does."""
    moment = datetime.datetime.fromtimestamp(int(since), datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S')
    lines = []
    if paths is None:  # the root daemon's own directory; the per-user one stays empty on a root-only install
        source = daemon_diagnostics.lines()
    else:
        source = [line for path in sorted(paths) for line in open(path, errors='replace')]
    for line in source:
        try:
            event = json.loads(line)
        except ValueError:
            continue
        if event.get('at', '') < moment or not str(event.get('category', '')).startswith(STALL_CATEGORIES):
            continue
        fields = event.get('fields') or {}
        detail = ' '.join('%s=%s' % (k, fields[k]) for k in STALL_FIELDS if fields.get(k))
        lines.append('%s %s/%s %s' % (event['at'], event.get('category'), event.get('code', ''), detail))
    return sorted(lines)[-limit:]


def leg_logs(label, since, run=None):
    """Write the machine's sshd and daemon log lines since `since` to an owner-only diagnostics file; -> its path."""
    run, parts = run or subprocess.run, []
    for name, script in LEG_LOGS:
        try:
            done = run(['sh', '-c', script.replace('%d', str(int(since)))], capture_output=True, text=True, timeout=20)
            parts.append('== %s\n%s' % (name, (done.stdout + done.stderr).strip()))
        except (subprocess.SubprocessError, OSError) as problem:
            parts.append('== %s\nnot collected: %s' % (name, problem))
    try:
        events = '\n'.join(daemon_events_since(since)) or 'none'
    except (RuntimeError, subprocess.SubprocessError, OSError) as problem:  # never hide the leg's own failure
        events = 'not collected: %s' % problem
    parts.append('== daemon events\n' + events)
    path = os.path.join(tempfile.gettempdir(), 'paperboat-f1-error-leg-' + uuid.uuid4().hex)
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, 'w') as output:
        output.write('leg %s since @%d\n%s\n' % (label, since, '\n'.join(parts)))
    return path


def cold(binary, command, target, argv, expected, label=''):
    """One leg from its own daemon restart; the 5 s start the moment the restart returns. A failed leg keeps the
    machine's own logs of its time before the next leg restarts the daemon."""
    since = time.time()
    try:
        restart_local(binary)
        attempt(binary, command, target, argv, expected, time.monotonic())
    except Exception:
        time.sleep(3)  # the daemon's own 10 s stream bound ends after the leg's: let it record why
        leg_logs(label or command, since)
        raise


def restart_local(binary):
    result = winhost.run_pb(binary, ['service', 'restart'], 120)
    if result.returncode:
        raise RuntimeError('pb service restart failed: ' + result.stderr.decode(errors='replace')[-200:])


# Windows client: ssh + sshpass + powershell cost about 3.6 s a call (measured), most of the 5 s. So every leg's restart and the
# leg run back to back in ONE script on the device, and each leg is timed there (Stopwatch), as the product sees it.
# Every attempt keeps its start, length, exit and stderr (a killed pb keeps what it printed before the kill), and every
# leg keeps the daemon's own connection events of its window: a 5.3 s exec peer (G-47, full2) kept only "no answer".
DEVICE_LEGS = r'''
$pb=$req.pb
function Call($argv,$ms){$p=New-Object Diagnostics.Process;$p.StartInfo.FileName=$pb
$p.StartInfo.Arguments=(($argv|ForEach-Object{if($_ -match '\s'){'"'+$_+'"'}else{$_}}) -join ' ')
$p.StartInfo.RedirectStandardOutput=$true;$p.StartInfo.RedirectStandardError=$true;$p.StartInfo.UseShellExecute=$false;$p.StartInfo.CreateNoWindow=$true
[void]$p.Start();$o=$p.StandardOutput.ReadToEndAsync();$e=$p.StandardError.ReadToEndAsync()
if(-not $p.WaitForExit([int][math]::Max(1,$ms))){try{$p.Kill()}catch{};[void]$p.WaitForExit(2000)
$so='';if($e.Wait(2000)){$so=$e.Result};return @{rc=-1;out='';err=('no answer, killed after '+[int]$ms+' ms; stderr before the kill: '+$so.Trim())}}
@{rc=$p.ExitCode;out=$o.Result;err=$e.Result}}
$diag=Join-Path $env:ProgramData 'Paperboat\root\diagnostics'
$cats='^(peer_stream|stream_open|peer_connect|transport|terminal|lifecycle)'
function Events($since){$out=@();foreach($f in @(Get-ChildItem -LiteralPath $diag -Filter 'events-*.ndjson' -ErrorAction SilentlyContinue)){
$text='';try{$fs=[IO.File]::Open($f.FullName,'Open','Read','ReadWrite,Delete');try{$text=(New-Object IO.StreamReader($fs)).ReadToEnd()}finally{$fs.Dispose()}}catch{continue}
foreach($line in ($text -split "\r?\n")){if($line -notmatch '"at":"([^"]+)"'){continue};$at=$Matches[1]
if($at -lt $since -or $line -notmatch ('"category":"'+$cats.Substring(1))){continue};try{$v=$line|ConvertFrom-Json}catch{continue};$d=@()
foreach($k in 'step','state','duration_ms','component','cause','error_chain','source_file','source_line'){if($v.fields.$k){$d+=($k+'='+$v.fields.$k)}}
$out+=($at+' '+$v.category+'/'+$v.code+' '+($d -join ' '))}};@($out|Sort-Object|Select-Object -Last 40)}
$res=foreach($l in $req.legs){$since=[DateTime]::UtcNow.ToString('yyyy-MM-ddTHH:mm:ss')
$rw=[Diagnostics.Stopwatch]::StartNew();$r=Call @('service','restart') 120000;$restart=[math]::Round($rw.Elapsed.TotalSeconds,2)
if($r.rc){throw ('pb service restart failed: '+$r.rc+': '+$r.err.Trim())}
$w=[Diagnostics.Stopwatch]::StartNew();$ok=$false;$why='no attempt';$tries=@()
$limit=[double]$l.deadline
while(-not $ok -and $w.Elapsed.TotalSeconds -lt $limit){$at=$w.Elapsed.TotalSeconds
$r=Call (@($l.command,$l.target,'--')+@($l.argv)) (($limit-$at)*1000)
$ok=($r.rc -eq 0) -and (($r.out -split "\r?\n") -contains [string]$l.expected)
$err=[string]$r.err;$err=$err.Trim();if($err.Length -gt 400){$err=$err.Substring(0,400)}
$tries+=[pscustomobject]@{at=[math]::Round($at,2);s=[math]::Round($w.Elapsed.TotalSeconds-$at,2);rc=$r.rc;ok=$ok;err=$err}
if(-not $ok){$why='exit '+$r.rc+': '+$err;Start-Sleep -Milliseconds 250}}
$seconds=[math]::Round($w.Elapsed.TotalSeconds,1)
if(-not $ok){Start-Sleep -Seconds 3}
[pscustomobject]@{leg=$l.label;ok=$ok;seconds=$seconds;limit=$limit;why=$why;restart_s=$restart;attempts=@($tries);events=@(Events $since)}}
[Console]::Out.Write((ConvertTo-Json -InputObject @($res) -Compress -Depth 5))
'''


def leg_detail(r):
    """The attempts of one Windows leg (start, length, exit, stderr) and its daemon events, one per line."""
    lines = ['  pb service restart took %.2fs' % r['restart_s']] if r.get('restart_s') is not None else []
    for t in r.get('attempts') or []:
        lines.append('  attempt at +%.2fs took %.2fs: exit %s%s' % (t['at'], t['s'], t['rc'], (': ' + t['err']) if t.get('err') else ''))
    events = r.get('events') or []
    lines.append('  daemon events: ' + ('none' if not events else ''))
    lines.extend('    ' + e for e in events)
    return lines


def legs_verdict(results):
    """One line per leg with its time inside Windows and every attempt behind it; a RuntimeError naming every leg that
    missed the deadline or failed, with its attempts and daemon events."""
    for r in results:
        print('%s %s %.1fs inside Windows (limit %.0fs)' % ('PASS' if r['ok'] else 'FAIL', r['leg'], r['seconds'], r['limit']))
        print('\n'.join(leg_detail(r)))
    failed = ['%s: %s after %.1fs, over its %.0fs limit\n%s' % (r['leg'], r['why'], r['seconds'], r['limit'], '\n'.join(leg_detail(r)))
              for r in results if not r['ok']]
    if failed:
        raise RuntimeError('still failing after the restart: ' + '; '.join(failed))


def leg_order(own, peer):
    """(command, label, target) of the four legs, each cold."""
    return [(command, label, target) for command in ('exec', 'ssh') for label, target in (('self', own), ('peer', peer))]


def windows_legs(binary, own, peer):
    legs = []
    for command, label, target in leg_order(own, peer):
        argv, expected = probe(binary, target, command)
        legs.append({'label': '%s %s' % (command, label), 'command': command, 'target': target, 'argv': argv, 'expected': expected, 'deadline': DEADLINE[command]})
    out = binary.device.ps('exec-ssh-after-restart', DEVICE_LEGS, timeout=360, pb=binary.exe, legs=legs)[1]
    legs_verdict(json.loads(out))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('peer')
    parser.add_argument('--self', dest='own', help='this machine\'s alias (skips the machine list lookup: 128 machines take minutes on Windows)')
    args = parser.parse_args()
    binary = winhost.pb_path()
    if args.own:
        own = args.own
    else:
        machine_id = registration()['machine_id']
        aliases = [m['alias'] for m in invoke(binary, 'machine', 'list', '--all', '--json')['machines'] if m['id'] == machine_id]
        if len(aliases) != 1:
            raise RuntimeError('machine list has %d entries for this machine id %s; pass --self <alias>' % (len(aliases), machine_id))
        own = aliases[0]
    if hasattr(binary, 'device'):  # a Windows client: every restart and leg run inside the device
        windows_legs(binary, own, args.peer)
        print('{"check": "exec-ssh-after-restart", "status": "PASS", "deadline_s": {"exec": %d, "ssh": %d}}' % (DEADLINE['exec'], DEADLINE['ssh']))
        return
    before = registration()
    steps = []
    for command, label, target in leg_order(own, args.peer):
        argv, expected = probe(binary, target, command)
        steps.append(('%s %s' % (command, label), lambda c=command, t=target, a=argv, e=expected, n='%s %s' % (command, label): cold(binary, c, t, a, e, n)))
    # One after the other, each from its own restart with its own 5 s: a blackout after any restart fails its leg; four at once
    # contend for the same connections and are slower than any one.
    run_all(*steps)
    if registration() != before:
        raise RuntimeError('the daemon restarts changed the enrolled identity')
    print(json.dumps({'check': 'exec-ssh-after-restart', 'target': args.peer, 'status': 'PASS', 'enrollment_unchanged': True,
                      'deadline_s': DEADLINE}))


if __name__ == '__main__':
    main()
