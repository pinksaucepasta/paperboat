"""The configured test environment's edges, for the rows that must name one (G-62, G-63): the release
regions of the operator-local release config (`$E2E_RELEASE_CONFIG`, else
`~/.config/paperboat-release/release.json`, the same config G-58 reads), each region's pbh edge container,
its control_url and its configured public TCP idle timeout; and the tagged, dead-man-timed cut of one edge
off the control server (G-62), ported from the deleted staging_edge_outage.py. Nothing here names a host,
address or domain of its own: regions come from the config, the control server from the run's configured
API URL, the cut address from resolving that name on the edge host.
"""
import json
import os
import shlex
import subprocess
from collections import namedtuple
from pathlib import Path

from e2e.core import verdict as V

SHAPE = 'a JSON object with non-empty "regions" (each with "name" and an ssh "host") and "vantages" (each with "name" and an ssh "host"), like deploy/release.example.json'
EDGE = "--filter 'name=paperboat-pbh-.*-edge'"  # pbh's edge container (deploy/check-edges.sh, as G-58)
CONTAINER = f"docker ps -q {EDGE} | head -1"
NODE_SCAN = (f"docker ps -q {EDGE} | xargs -r docker inspect --format '{{{{range .Config.Env}}}}{{{{println .}}}}{{{{end}}}}'"
             " | grep -x 'PAPERBOAT_SENTRY_NODE=node_[0-9a-f-]*'")
DEPLOYMENT = ("c=$(%s); f=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination \"/state\"}}{{.Source}}{{end}}{{end}}' $c); "
              "sudo -n cat \"$f/deployment.json\"") % CONTAINER
OUTAGE_DEAD_MAN = 420  # the edge host removes the cut itself after this, whatever happens to the cell

Edge = namedtuple('Edge', 'region host container node control_url idle_seconds')


def remote(host, script, timeout=120):
    """(exit code, stdout and stderr) of a script on a release-config host (root over ssh, as deploy/release.py)."""
    try:
        done = subprocess.run(['ssh', '-o', 'BatchMode=yes', '-o', 'ConnectTimeout=10', host, script],
                              capture_output=True, text=True, timeout=timeout)
    except subprocess.TimeoutExpired:
        return 124, f'timed out after {timeout}s'
    return done.returncode, done.stdout + done.stderr


def config_path():
    """The operator-local release config, resolved per call (a selftest can point E2E_RELEASE_CONFIG at its own file)."""
    return Path(os.environ.get('E2E_RELEASE_CONFIG') or Path.home() / '.config' / 'paperboat-release' / 'release.json')


def release_config():
    path = config_path()
    try:
        config = json.loads(path.read_text())
    except (OSError, ValueError) as problem:
        raise V.SetupError(f'no usable release config at {path} (set E2E_RELEASE_CONFIG to its path or place it '
                           f'there): it must be {SHAPE}: {problem}') from None
    if not config.get('regions') or not config.get('vantages'):
        raise V.SetupError(f'{path} (E2E_RELEASE_CONFIG) names no regions or vantages: it must be {SHAPE} '
                           f'(have regions: {bool(config.get("regions"))}, vantages: {bool(config.get("vantages"))})')
    return config


def edges(config):
    """Every release region's edge as an Edge: container id, node id, the control_url its deployment reports
    to, and its effective public TCP idle timeout in seconds (its configured value, or the edge default of
    3600 s when the deployment sets none). A region whose edge or deployment cannot be read is a SetupError
    naming the region: a row must never guess which edge it is disturbing."""
    found = []
    for region in config['regions']:
        host = region['host']
        code, container = remote(host, CONTAINER, 60)
        container = container.strip().splitlines()[0] if code == 0 and container.strip() else ''
        code, node = remote(host, NODE_SCAN, 60)
        node = node.strip().rsplit('=', 1)[-1] if code == 0 and 'PAPERBOAT_SENTRY_NODE=' in node else ''
        code, deployment = remote(host, DEPLOYMENT, 60)
        try:
            data = json.loads(deployment)
        except ValueError:
            data = {}
        if not container or not data.get('control_url'):
            raise V.SetupError(f'the {region["name"]} region\'s edge container and deployment could not be read '
                               f'(container: {container or "none"}, deployment: {"read" if data else "unreadable"})')
        idle_ns = data.get('public_tcp_idle_timeout') or 0
        found.append(Edge(region['name'], host, container, node, str(data['control_url']).rstrip('/'),
                          idle_ns / 1e9 if idle_ns else 3600.0))
    return found


def serving(api_url, edges_found):
    """The edges whose deployment reports to the configured API (the test environment this run points at)."""
    wanted = api_url.rstrip('/')
    return [edge for edge in edges_found if edge.control_url.rstrip('/') == wanted]


def cut_rules(netns, port, address, tag):
    """(insert, undo) shell for the edge host's root: DROP everything this edge sends to the control server
    on its control port, tagged with this run's id so the undo removes only these rules."""
    matches = ['-p tcp --dport %d' % port, '-d %s' % address]
    comment = '-m comment --comment %s' % tag
    insert = ' && '.join('%s iptables -I OUTPUT %s %s -j DROP' % (netns, match, comment) for match in matches)
    undo = '; '.join('while %s iptables -D OUTPUT %s %s -j DROP 2>/dev/null; do :; done' % (netns, match, comment) for match in matches)
    return insert, undo


def drop_packets(rules_text, tag):
    """Packets matched by this run's tagged DROP rules in an `iptables -L OUTPUT -v -n -x` listing."""
    total = 0
    for line in (rules_text or '').splitlines():
        if tag in line:
            fields = line.split()
            if fields and fields[0].isdigit():
                total += int(fields[0])
    return total


def netns_of(edge):
    """The namespace command of the edge container on its host ('' when it is not running)."""
    code, out = remote(edge.host, "docker inspect -f '{{.State.Pid}}' %s" % edge.container, 60)
    pid = out.strip()
    if code or not pid.isdigit() or int(pid) < 2:
        return ''
    return 'nsenter -t %s -n' % pid


def rules_of(edge, netns):
    code, out = remote(edge.host, 'sudo -n %s iptables -L OUTPUT -v -n -x' % netns, 60)
    return out if code == 0 else ''


def apply_cut(t, edge, netns, port, address, tag):
    """The dead man first (the host removes the rules itself after OUTAGE_DEAD_MAN seconds, whatever happens
    to this process), then the tagged DROP rules. Returns the undo shell; the caller registers its removal
    as a cleanup before calling this."""
    insert, undo = cut_rules(netns, port, address, tag)
    dead = 'nohup sh -c %s >/dev/null 2>&1 </dev/null &' % shlex.quote('sleep %d; %s' % (OUTAGE_DEAD_MAN, undo))
    code, out = remote(edge.host, 'sudo -n sh -c %s' % shlex.quote(dead), 60)
    if code:
        raise V.CheckFailed(f'the dead-man timer for the {edge.region} edge cut could not be started: {out.strip()[-200:]}')
    code, out = remote(edge.host, 'sudo -n sh -c %s' % shlex.quote(insert), 60)
    if code:
        raise V.CheckFailed(f'the {edge.region} edge could not be cut off the control server: {out.strip()[-200:]}')
    t.log(f'{edge.region}: cut off the control server ({address}:{port}, tag {tag}, dead man {OUTAGE_DEAD_MAN} s)')
    return undo


def lift_cut(edge, undo):
    """Remove the tagged rules now and say whether they are gone. The dead man still runs later; removing
    already-removed rules is its no-op undo loop."""
    remote(edge.host, 'sudo -n sh -c %s' % shlex.quote(undo), 60)
