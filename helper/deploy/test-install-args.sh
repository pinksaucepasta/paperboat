#!/usr/bin/env bash
# Exercises install.sh's arguments. Every tool it would run is a stub, so nothing is installed.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }
mkdir -p "$tmp/bin"
installer=$here/install.sh
# curl stops the installer right after its flags are accepted; the other tools only have to exist.
# systemctl stub: the unit is absent (fresh host) unless $installed is set.
for tool in tar sha256sum install timeout sudo; do printf '#!/bin/sh\nexit 0\n' > "$tmp/bin/$tool"; done
printf '#!/bin/sh\n[ -n "$installed" ]\n' > "$tmp/bin/systemctl"
printf '#!/bin/sh\necho "STUB curl" >&2\nexit 77\n' > "$tmp/bin/curl"
chmod +x "$tmp"/bin/*
run() { PATH="$tmp/bin:$PATH" setsid sh "$installer" "$@" < /dev/null 2>&1; } # setsid: no controlling terminal

out=$(run --relay --edge) && fail "two component flags were accepted"
grep -q 'only one of' <<< "$out" || fail "two flags error: $out"

out=$(run) && fail "a new server without an install line did not fail"
grep -q 'Add server' <<< "$out" || fail "no word about where the install line is: $out"
! grep -q STUB <<< "$out" || fail "installer went on without an install line"
out=$(installed=1 run || true)
grep -q 'STUB curl' <<< "$out" || fail "an upgrade asked for an install line: $out"
for flag in --relay --edge --both; do
  out=$(run "$flag" --endpoint-host 203.0.113.10 || true)
  grep -q 'STUB curl' <<< "$out" || fail "$flag stopped early: $out"
done

out=$(PAPERBOAT_JOIN=pbj_secret run || true)
grep -q 'incomplete' <<< "$out" || fail "a line without --api: $out"
out=$(run --api https://api.example.test || true)
grep -q 'incomplete' <<< "$out" || fail "a line without its token: $out"
! grep -q STUB <<< "$out" || fail "an incomplete line went on: $out"

# The token reaches pbh in a file and is in no command line: a run whose downloads and package are stubs.
mkdir -p "$tmp/join"; cp "$tmp"/bin/* "$tmp/join"
printf '#!/bin/sh\nfor last; do :; done\ncase $last in *SHA256SUMS) echo "# paperboat-release selfhost-2026.12.24.1" > "$last"; for a in amd64 arm64; do printf "%%064d  paperboat-selfhost-linux-$a.tar.gz\\n" 0; done >> "$last" ;; *) : > "$last" ;; esac\n' > "$tmp/join/curl"
printf '#!/bin/sh\nexit 0\n' > "$tmp/join/ssh-keygen"
printf '#!/bin/sh\n[ "$1" = -tzf ] && exit 0\nfor last; do :; done\nprintf "#!/bin/sh\\necho pbh \\"\\$@\\" >> $join_log\\nwhile [ \\$1 != --join-file ]; do shift; done\\nstat -c %%%%a \\$2 >> $join_log\\ncat \\$2 >> $join_log\\nexit 9\\n" > "$last/pbh"\nchmod +x "$last/pbh"\necho "{}" > "$last/images.json"\n' > "$tmp/join/tar"
export join_log=$tmp/join.log
chmod +x "$tmp"/join/*
PATH="$tmp/join:$PATH" PB_VERSION=2026.12.24.1 PAPERBOAT_JOIN=pbj_secret setsid sh "$installer" --endpoint-host 203.0.113.10 --api https://api.example.test < /dev/null > "$tmp/join.out" 2>&1 &&
  fail "a line pbh refused was installed"
grep -q '^pbh check-host --api https://api.example.test --join-file ' "$join_log" || fail "pbh was not asked first: $(cat "$tmp/join.out" "$join_log")"
[ "$(sed -n 2p "$join_log")" = 600 ] && [ "$(sed -n 3p "$join_log")" = pbj_secret ] || fail "the token file: $(cat "$join_log")"
[ "$(wc -l < "$join_log")" -eq 3 ] || fail "something ran after pbh refused the line: $(cat "$join_log")"
! grep -q pbj_secret <<< "$(sed -n 1p "$join_log")" || fail "the token is in a command line"
# Elevation (only as a normal user): a passwordless sudo is never asked to validate (-v would prompt);
# a sudo that needs a password still prompts once with -v.
if [ "$(id -u)" -ne 0 ]; then
  printf '#!/bin/sh\necho "sudo $*" >> "$sudo_log"\n[ "$*" = "-n true" ] && exit "${sudo_n_rc:-0}"\n[ "$1" = -v ] && exit "${sudo_v_rc:-0}"\nexit 0\n' > "$tmp/bin/sudo"
  export sudo_log=$tmp/sudo.log
  : > "$sudo_log"; out=$(sudo_v_rc=1 run --relay || true)
  grep -q 'STUB curl' <<< "$out" || fail "passwordless sudo stopped early: $out"
  ! grep -qx 'sudo -v' "$sudo_log" || fail "passwordless sudo was asked to validate: $(cat "$sudo_log")"
  : > "$sudo_log"; out=$(sudo_n_rc=1 run --relay || true)
  grep -qx 'sudo -v' "$sudo_log" || fail "password sudo did not prompt: $(cat "$sudo_log")"
  grep -q 'STUB curl' <<< "$out" || fail "password sudo stopped early: $out"
fi
echo "ok"
