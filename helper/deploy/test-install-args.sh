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
printf '#!/bin/sh\n[ "$1" != test ]\n' > "$tmp/bin/sudo" # none of the files the installer looks for is there
printf '#!/bin/sh\necho "STUB curl" >&2\nexit 77\n' > "$tmp/bin/curl"
chmod +x "$tmp"/bin/*
run() { PATH="$tmp/bin:$PATH" setsid sh "$installer" "$@" < /dev/null 2>&1; } # setsid: no controlling terminal

out=$(installed=1 run || true)
grep -q 'STUB curl' <<< "$out" || fail "an upgrade asked for an install command: $out"

out=$(PAPERBOAT_JOIN=pbj_secret run || true)
grep -q 'incomplete' <<< "$out" || fail "a command without --api: $out"
out=$(run --api https://api.example.test || true)
grep -q 'incomplete' <<< "$out" || fail "a command without its token: $out"
! grep -q STUB <<< "$out" || fail "an incomplete command went on: $out"

# The token reaches pbh in a file and is in no command line: a run whose downloads and package are stubs.
mkdir -p "$tmp/join"; cp "$tmp"/bin/* "$tmp/join"
printf '#!/bin/sh\nfor last; do :; done\ncase $last in *SHA256SUMS) echo "# paperboat-release selfhost-2026.12.24.1" > "$last"; for a in amd64 arm64; do printf "%%064d  paperboat-selfhost-linux-$a.tar.gz\\n" 0; done >> "$last" ;; *) : > "$last" ;; esac\n' > "$tmp/join/curl"
printf '#!/bin/sh\nexit 0\n' > "$tmp/join/ssh-keygen"
printf '#!/bin/sh\n[ "$1" = -tzf ] && exit 0\nfor last; do :; done\nprintf "#!/bin/sh\\necho pbh \\"\\$@\\" >> $join_log\\nwhile [ \\$1 != --join-file ]; do shift; done\\nstat -c %%%%a \\$2 >> $join_log\\ncat \\$2 >> $join_log\\nexit 9\\n" > "$last/pbh"\nchmod +x "$last/pbh"\necho "{}" > "$last/images.json"\n' > "$tmp/join/tar"
export join_log=$tmp/join.log
printf '#!/bin/sh\ncase $1 in test) exit 1 ;; */pbh) echo elevated >> "$join_log"; exec "$@" ;; esac\n' > "$tmp/join/sudo"
printf '#!/bin/sh\n[ "$1" = -u ] && echo 1000\n' > "$tmp/join/id"
chmod +x "$tmp"/join/*
PATH="$tmp/join:$PATH" PB_VERSION=2026.12.24.1 PAPERBOAT_JOIN=pbj_secret setsid sh "$installer" --endpoint-host 203.0.113.10 --api https://api.example.test < /dev/null > "$tmp/join.out" 2>&1 &&
  fail "a command pbh refused was installed"
[ "$(sed -n 1p "$join_log")" = elevated ] || fail "a node's own credential is only root's to read: $(cat "$join_log")"
sed -i 1d "$join_log"
grep -q '^pbh check-host --api https://api.example.test --join-file ' "$join_log" || fail "pbh was not asked first: $(cat "$tmp/join.out" "$join_log")"
[ "$(sed -n 2p "$join_log")" = 600 ] && [ "$(sed -n 3p "$join_log")" = pbj_secret ] || fail "the token file: $(cat "$join_log")"
[ "$(wc -l < "$join_log")" -eq 3 ] || fail "something ran after pbh refused the command: $(cat "$join_log")"
! grep -q pbj_secret <<< "$(sed -n 1p "$join_log")" || fail "the token is in a command line"
# The switch of pbh's own error reports reaches its first command.
: > "$join_log"
PATH="$tmp/join:$PATH" PB_VERSION=2026.12.24.1 PAPERBOAT_JOIN=pbj_secret PAPERBOAT_TELEMETRY=off setsid sh "$installer" --api https://api.example.test < /dev/null > "$tmp/join.out" 2>&1 && fail "the refused command went on"
grep -q '^pbh check-host .* --no-telemetry$' "$join_log" || fail "pbh was not told to send no reports: $(cat "$join_log")"
# Without PB_VERSION it is the release GitHub marks Latest, never just the newest tag: that can be a release only our own servers try.
mkdir -p "$tmp/latest"; cp "$tmp"/bin/* "$tmp/latest"
printf '#!/bin/sh\necho "curl $*" >> "$latest_log"\ncase "$*" in *releases/latest*) echo https://github.com/example/paperboat/releases/tag/2026.12.20.3 ;; *) exit 77 ;; esac\n' > "$tmp/latest/curl"
latest_log=$tmp/latest.log PATH="$tmp/latest:$PATH" setsid sh "$installer" --relay < /dev/null > "$tmp/latest.out" 2>&1 && fail "a download that failed went on"
grep -q '/releases/download/selfhost-2026.12.20.3/SHA256SUMS ' "$tmp/latest.log" || fail "not the Latest release: $(cat "$tmp/latest.log")"

# A full disk: the new files do not fit beside the old ones, so the running service is never touched and nothing is left over.
mkdir -p "$tmp/full"; cp "$tmp"/join/* "$tmp/full"
printf '#!/bin/sh\n[ "$1" = -tzf ] && exit 0\nfor last; do :; done\nprintf "#!/bin/sh\\nexit 0\\n" > "$last/pbh"\nchmod +x "$last/pbh"\necho "{}" > "$last/images.json"\n' > "$tmp/full/tar"
printf '#!/bin/sh\necho "install $*" >> "$full_log"\ncase "$*" in *images.json.new) echo "No space left on device" >&2; exit 1 ;; esac\n' > "$tmp/full/install"
printf '#!/bin/sh\necho "systemctl $*" >> "$full_log"\n' > "$tmp/full/systemctl"
printf '#!/bin/sh\necho "rm $*" >> "$full_log"\nexec /bin/rm "$@"\n' > "$tmp/full/rm"
printf '#!/bin/sh\n[ "$1" != --version ] || echo "Docker version 27.1.0, build x"\n' > "$tmp/full/docker"
printf '#!/bin/sh\n[ "$1" = -n ] && exit 0\nexec "$@"\n' > "$tmp/full/sudo"
chmod +x "$tmp"/full/*
full_log=$tmp/full.log PATH="$tmp/full:$PATH" PB_VERSION=2026.12.24.1 setsid sh "$installer" --relay < /dev/null > "$tmp/full.out" 2>&1 && fail "a full disk was not noticed"
grep -q 'free disk space' "$tmp/full.out" || fail "the full disk is not named: $(cat "$tmp/full.out")"
! grep -qE '^systemctl (stop|restart|disable)' "$tmp/full.log" || fail "a full disk stopped the service: $(cat "$tmp/full.log")"
grep -q '^rm .*pbh.new' "$tmp/full.log" || fail "half-written files stay: $(cat "$tmp/full.log")"

# The command alone. Files the installer looks for on this machine are the ones in $kept; everything it runs is a stub that says so.
mkdir -p "$tmp/alone"; cp "$tmp"/join/* "$tmp/alone"
printf '#!/bin/sh\n[ "$1" = -tzf ] && exit 0\nfor last; do :; done\nprintf "#!/bin/sh\\necho pbh \\"\\$@\\" >> $alone_log\\n" > "$last/pbh"\nchmod +x "$last/pbh"\necho "{}" > "$last/images.json"\n' > "$tmp/alone/tar"
printf '#!/bin/sh\n[ "$1" = -n ] && exit 0\ncase "$1 $2" in "test -f") case ",$kept," in *",${3##*/},"*) exit 0 ;; esac; exit 1 ;; */pbh\\ *) echo "pbh $2" >> "$alone_log"; exit 0 ;; docker*) exit 0 ;; esac\nexit 0\n' > "$tmp/alone/sudo"
printf '#!/bin/sh\necho "Docker version 27.1.0, build x"\n' > "$tmp/alone/docker"
printf '#!/bin/sh\n[ "$1" = -u ] && echo 1000\n' > "$tmp/alone/id"
printf '#!/bin/sh\n[ "$1" != is-active ] && [ -n "$installed" ]\n' > "$tmp/alone/systemctl"
chmod +x "$tmp"/alone/*
export alone_log=$tmp/alone.log
alone() { : > "$alone_log"; PATH="$tmp/alone:$PATH" PB_VERSION=2026.12.24.1 "$@" sh "$installer" < /dev/null 2>&1; }
ran() { grep -v check-host "$alone_log" | tr '\n' ' '; }
# A terminal of its own, although stdin is not one, as with curl | sh.
terminal() { python3 -c 'import os, pty, sys; sys.exit(os.waitstatus_to_exitcode(pty.spawn(sys.argv[1:])))' "$@"; }
case=0
while read -r installed kept want; do
  case=$((case + 1)); export installed=${installed#no} kept
  out=$(alone terminal) || [[ $want == refused:* ]] || fail "the command alone, case $case: $out"
  [[ $want != refused:* ]] || { grep -q "${want#*:}" <<< "$out" && [ ! -s "$alone_log" ] || fail "case $case: $out"; want=; }
  [ "$(ran)" = "${want:+pbh $want }" ] || fail "the command alone, case $case, ran '$(ran)', not '$want': $out"
done <<'CASES'
no - setup
no paperboat.env setup
yes paperboat.env setup
yes paperboat.env,server.json refused:pbh update
yes paperboat.env,machine.json refused:pbh update
yes selfhost.json install
no selfhost.json refused:was uninstalled
CASES
export installed='' kept=''
out=$(alone setsid) || fail "without a terminal: $out"
grep -q 'pbh setup' <<< "$out" && [ -z "$(ran)" ] || fail "without a terminal: $out, ran $(ran)"
unset installed kept

# Elevation (only as a normal user): a passwordless sudo is never asked to validate (-v would prompt);
# a sudo that needs a password still prompts once with -v.
if [ "$(id -u)" -ne 0 ]; then
  printf '#!/bin/sh\necho "sudo $*" >> "$sudo_log"\n[ "$*" = "-n true" ] && exit "${sudo_n_rc:-0}"\n[ "$1" = -v ] && exit "${sudo_v_rc:-0}"\nexit 0\n' > "$tmp/bin/sudo"
  export sudo_log=$tmp/sudo.log
  : > "$sudo_log"; out=$(sudo_v_rc=1 run --endpoint-host 203.0.113.10 || true)
  grep -q 'STUB curl' <<< "$out" || fail "passwordless sudo stopped early: $out"
  ! grep -qx 'sudo -v' "$sudo_log" || fail "passwordless sudo was asked to validate: $(cat "$sudo_log")"
  : > "$sudo_log"; out=$(sudo_n_rc=1 run --endpoint-host 203.0.113.10 || true)
  grep -qx 'sudo -v' "$sudo_log" || fail "password sudo did not prompt: $(cat "$sudo_log")"
  grep -q 'STUB curl' <<< "$out" || fail "password sudo stopped early: $out"
fi
echo "ok"
