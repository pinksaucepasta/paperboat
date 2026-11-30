#!/bin/sh
# One-time, by hand, as root on the server host (deploy/README.md 'Server logs are kept for 7 days'):
#   sh setup-server-journal.sh          let the host journal hold 7 days of server logs (the retention target)
#   sh setup-server-journal.sh check    the cap, the free space and how many days of server logs fit
# It restarts only rsyslog and systemd-journald, never a container. rollout-server.py starts the server on the journal
# only once this has run (the drop-in below), and the running server moves at the next rollout.
set -eu
# Retention target: 7 days (user decision 2026-11-30). A week of server lines was 27 GiB on 2026-11-30: 137,000 lines an hour, 1,274 bytes each in the journal.
max_use=${SERVER_JOURNAL_MAX_USE_GB:-32}  # 27 GiB a week plus ~18 % headroom
# journald never takes the disk below this (user: at least 10 GB). Measured 2026-11-30 after the backup cleanup: 75 GB disk,
# 25 GB used (2.4 GB of it journal), so a full 32 GB cap leaves about 18 GB free.
keep_free=${SERVER_JOURNAL_KEEP_FREE_GB:-10}
line_bytes=1274
dropin=/etc/systemd/journald.conf.d/50-paperboat-server.conf
syslog_rule=/etc/rsyslog.d/00-paperboat-server.conf
case "$max_use$keep_free" in *[!0-9]*) echo 'The SERVER_JOURNAL_ sizes are whole gigabytes.' >&2; exit 64 ;; esac

check() {
  [ -f "$dropin" ] || echo 'not set up: the journal has its default cap'
  # The effective values: the last one wins across journald.conf and every drop-in, not only ours.
  systemd-analyze cat-config systemd/journald.conf 2>/dev/null \
    | grep -E '^(Storage|SystemMaxUse|SystemKeepFree|RateLimitIntervalSec|RateLimitBurst)=' \
    | awk -F= '{v[$1]=$0} END {for (k in v) print "effective " v[k]}' | sort
  if [ ! -d /var/log/journal ]; then echo 'no /var/log/journal: the journal is not persistent yet (run the setup)'; return 0; fi
  used=$(du -sB1 /var/log/journal | cut -f1)
  free=$(df -B1 --output=avail /var/log/journal | tail -n 1 | tr -d ' ')
  hour=$(journalctl -q -t paperboat-server --since '-1 hour' -o cat --no-pager | wc -l)
  oldest=$(journalctl -q -t paperboat-server -o short-iso --no-pager | head -n 1 | cut -d ' ' -f 1)
  echo "journal: $((used >> 30)) GiB used, $((free >> 30)) GiB free on its disk"
  echo "oldest server line: ${oldest:-none yet}; server lines in the last hour: $hour"
  suppressed=$(journalctl -q -u systemd-journald --since '-1 day' -o cat --no-pager | grep -c 'Suppressed' || true)
  echo "journald rate-limit 'Suppressed' messages in the last day: $suppressed"
  [ "$suppressed" -eq 0 ] || echo 'WARNING: journald dropped log lines (rate limit): raise RateLimitBurst' >&2
  room=$((used + free - keep_free * 1073741824))
  [ "$room" -le $((max_use * 1073741824)) ] || room=$((max_use * 1073741824))
  [ "$room" -ge 0 ] || room=0
  if [ "$hour" -gt 0 ]; then
    tenths=$((room * 10 / (hour * 24 * line_bytes)))
    echo "at this rate about $((tenths / 10)).$((tenths % 10)) days of server logs fit"
    [ "$tenths" -ge 70 ] || echo 'WARNING: less than 7 days fit: grow the disk or log less' >&2
  fi
}

if [ "${1:-}" = check ]; then check; exit 0; fi
[ "$#" -eq 0 ] || { echo "usage: $0 [check]" >&2; exit 64; }
[ "$(id -u)" = 0 ] || { echo 'Run as root on the server host.' >&2; exit 1; }

# First: journald forwards every line to rsyslog, which would write the server's a second time into /var/log/syslog
# (about 1.2 GB a day). Only the server's tag is dropped there; the journal keeps it.
if command -v rsyslogd >/dev/null 2>&1; then
  echo ':programname, isequal, "paperboat-server" stop' > "$syslog_rule"
  chmod 0644 "$syslog_rule"
  rsyslogd -N1 >/dev/null 2>&1 || { rm -f "$syslog_rule"; echo 'rsyslog refused its configuration; nothing was changed.' >&2; exit 1; }
  systemctl try-restart rsyslog
fi

# Last: the journal's size. This file is also what tells rollout-server.py to use the journal.
mkdir -p /var/log/journal "$(dirname "$dropin")"
systemd-tmpfiles --create --prefix /var/log/journal
# The server writes ~38 lines a second, with bursts far above journald's default 10,000 per 30 s per service.
printf '[Journal]\nStorage=persistent\nSystemMaxUse=%sG\nSystemKeepFree=%sG\nRateLimitIntervalSec=30s\nRateLimitBurst=100000\n' \
  "$max_use" "$keep_free" > "$dropin"
chmod 0644 "$dropin"
systemctl restart systemd-journald || { rm -f "$dropin"; systemctl restart systemd-journald; echo 'journald did not restart with the new size; removed it.' >&2; exit 1; }
check
