#!/bin/bash
# stage_binary SRC HOST DEST: puts the build SRC at HOST:DEST (mode 755). Source it; HOST "local" is a plain copy.
# The build crosses the link once per host, gzipped and streamed: scp's SFTP stalled to 0.2-0.9 MB/s on the VM link
# (build host to Linux test VM/Linux test VM, 98 MB took 22 and 6 minutes, 2026-11-20) where a pipe held 1.7 MB/s and gzip halves the bytes.
# The host keeps the gunzipped build under /tmp/.pb-stage-<sha256>; every later staging of the same bytes is a
# host-local copy, and caches older than 12 h are swept so a 5 GB VM never fills up.
# SRC.gz beside SRC (with SRC.gz.sha256 naming SRC's sha256) is compressed once — by the build that made SRC
# (e2e/fixtures/build.py ensure_gz), or by the first staging of it here, under a flock so concurrent stagings
# compress once — and streamed as it is: the controller never gzips per host. A .gz whose sidecar does not name
# SRC's current sha256 is stale and is rebuilt, never streamed.
stage_gz_fresh() {
  [ -s "$1.gz" ] && [ -f "$1.gz.sha256" ] && [ "$(cat "$1.gz.sha256" 2>/dev/null)" = "$2" ]
}
stage_gzip() {
  local src=$1 full=$2
  if stage_gz_fresh "$src" "$full"; then cat "$src.gz"; return 0; fi
  if command -v flock >/dev/null 2>&1; then
    ( flock -x 9 || exit 1
      stage_gz_fresh "$src" "$full" || { gzip -c "$src" > "$src.gz.tmp.$$" && mv -f "$src.gz.tmp.$$" "$src.gz" \
        && printf '%s\n' "$full" > "$src.gz.sha256.tmp.$$" && mv -f "$src.gz.sha256.tmp.$$" "$src.gz.sha256"; } ) 9>"$src.gz.lock" \
      && stage_gz_fresh "$src" "$full" && { cat "$src.gz"; return 0; }
  fi
  gzip -c "$src"
}
stage_binary() {
  local src=$1 host=$2 dest=$3 full sum cache try
  if [ "$host" = local ]; then cp "$src" "$dest" && chmod 755 "$dest"; return; fi
  full=$(sha256sum "$src" | cut -d' ' -f1) || return 1
  sum=$(printf '%s' "$full" | cut -c1-24)
  cache=/tmp/.pb-stage-$sum
  for try in 1 2 3; do
    ssh -n "$host" "find /tmp -maxdepth 1 -name '.pb-stage-*' -mmin +720 -delete 2>/dev/null; [ -s $cache ] && cp $cache $dest" && return 0
    stage_gzip "$src" "$full" | ssh "$host" "gunzip > $cache.part.$$ && chmod 755 $cache.part.$$ && mv -f $cache.part.$$ $cache || { rm -f $cache.part.$$; exit 1; }"
  done
  return 1
}
