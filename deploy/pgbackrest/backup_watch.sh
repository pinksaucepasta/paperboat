#!/bin/bash
# Runs on the canary host (paperboat-backup-watch.timer). Checks the database host's pgBackRest backups and WAL archiving; alerts once per change on the canary channel
# (same as canary.py send_alert: alerts.log + t3 thread send $CANARY_ALERT_THREAD).
set -u
: "${BACKUP_DB_HOST:?set BACKUP_DB_HOST (the database host) in the EnvironmentFile}"
state=$HOME/.local/state/paperboat-backup-watch; mkdir -p "$state"
problems=$(timeout 40 ssh -o BatchMode=yes -o ConnectTimeout=10 "$BACKUP_DB_HOST" '
  for u in pgbackrest-backup@full pgbackrest-backup@diff; do
    systemctl is-failed -q $u.service && echo "$u.service failed: journalctl -u $u.service on db"; done
  sudo -u postgres psql -Atc "select case when failed_count>0 and coalesce(last_failed_time>last_archived_time,false)
    then '"'"'WAL archive-push failing since '"'"'||last_failed_time end from pg_stat_archiver where last_failed_time is not null" 2>&1
  sudo -u postgres psql -Atc "select '"'"'WAL archive lag: last archived '"'"'||last_archived_time from pg_stat_archiver
    where now()-last_archived_time > interval '"'"'60 min'"'"'" 2>&1' 2>&1) || problems="db backup check unreachable: ${problems:-ssh failed}"
problems=$(printf '%s\n' "$problems" | sed '/^$/d')
old=$(cat "$state/last" 2>/dev/null)
[ "$problems" = "$old" ] && exit 0
printf '%s\n' "$problems" > "$state/last"
if [ -n "$problems" ]; then msg="db backups RED: $problems"; else msg="db backups recovered"; fi
echo "$(date -u +%FT%TZ) $msg" >> "$HOME/.local/state/paperboat-canary/alerts.log" 2>/dev/null
[ -n "${CANARY_ALERT_THREAD:-}" ] && timeout 30 t3 thread send "$CANARY_ALERT_THREAD" "$msg" >/dev/null 2>&1
exit 0
