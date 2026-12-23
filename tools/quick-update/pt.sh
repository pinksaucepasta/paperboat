#!/bin/sh
# pt.sh start|stop (on the VM, user pb): a trivial local page on 127.0.0.1:18765 plus a pb preview and an ephemeral
# pb tunnel to it, as user units. start prints the two endpoints (temporary tunnel first). Port of Linux peer/feat/pt.sh.
set -u
D=$HOME/gap5/pt
case "$1" in
start)
 mkdir -p $D/www && echo ok > $D/www/index.html
 systemd-run --user -q --unit gap-http -p WorkingDirectory=$D/www python3 -m http.server 18765 --bind 127.0.0.1
 sleep 1
 systemd-run --user -q --unit gap-tunnel -p StandardOutput=file:$D/tunnel.out -p StandardError=file:$D/tunnel.err /usr/local/bin/pb preview 18765 --json
 systemd-run --user -q --unit gap-temporary -p StandardOutput=file:$D/temporary.out -p StandardError=file:$D/temporary.err /usr/local/bin/pb preview 18765 --json
 i=0; while [ $i -lt 40 ]; do
  p=$(grep -ho '"stable_endpoint":"[^"]*"' $D/temporary.out 2>/dev/null | head -1 | cut -d'"' -f4); t=$(grep -ho '"stable_endpoint":"[^"]*"' $D/tunnel.out 2>/dev/null | head -1 | cut -d'"' -f4)
  [ -n "$p" ] && [ -n "$t" ] && break; i=$((i+1)); sleep 1; done
 systemctl --user is-active gap-http gap-tunnel gap-temporary >&2
 [ -n "$p" ] && [ -n "$t" ] && echo "$p $t" ;;
stop)
 systemctl --user stop gap-tunnel gap-temporary gap-http 2>/dev/null; systemctl --user reset-failed gap-tunnel gap-temporary gap-http 2>/dev/null
 rm -rf $D; systemctl --user is-active gap-http gap-tunnel gap-temporary ;;
esac
