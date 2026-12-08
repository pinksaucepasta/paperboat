# Websocket survival check

A real edge, a real `pb` machine and a websocket held for 5 minutes with an echo every second.

- **60 s, edge restart by socket handover.** The held websocket must survive it. New HTTPS requests, new websockets
  and HTTP/3 requests must work during the drain and again once only the replacement is left.
- **180 s, the machine's active carrier is killed.** New HTTPS requests and new websockets opened right after must
  succeed within 1 s (standby carrier). The held websocket may drop only if it was on that carrier; that is reported,
  not failed.

Run it on a pool runner you hold (docker, Go, passwordless sudo, ports 80 and 443 free), never on a region node:

    tools/ws-survival-check/run.sh linuxpool-N                  # HEAD, about 15 minutes with builds
    tools/ws-survival-check/run.sh linuxpool-N origin/main      # another commit
    tools/ws-survival-check/run.sh linuxpool-N HEAD -- --handover-at -1 --kill-at 20 --duration 70   # carrier only

Logs land in `~/.cache/pb-ws-survival/<sha>-<time>/`: `check.log` (one line per second, the faults, the probes, every
`FAIL`, a `SUMMARY` and the `RESULT`), plus the server, edge (`edge-1` before the restart, `edge-2` after), relay and
machine logs.

Exit 0 pass, 1 an assertion failed (all are listed), 2 the check did not run, including a carrier kill that hit
nothing.

The carrier to kill is the machine socket that moves the bytes of a new websocket, found with iptables counters inside
the machine. Only that socket is killed (TCP: destroyed; QUIC: its UDP flow dropped), so a standby on another socket
stays up. A standby that shared the same UDP socket would be dropped with it.
