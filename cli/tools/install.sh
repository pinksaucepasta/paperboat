#!/bin/sh
# Paperboat installer for macOS and Linux.
#
# Installs pb from the latest GitHub release (or PB_VERSION), then adds this computer to your account. It
# downloads the release's SHA256SUMS and SHA256SUMS.sig, verifies the signature with the release key below, and
# only then trusts the hash of the binary. It talks to GitHub only, never a Paperboat server. The script is the
# same for every release; each release also publishes it as an asset, which the install address serves.
#
# Usage:
#   curl -fsSL <installer address> | sh
#   curl -fsSL <installer address> | sh -s -- [options]     (options: see --help)
#
# Environment (all optional):
#   PB_TOKEN               enrollment token from the console (Add machine); pairs this computer
#   PB_RECIPE              recipe token (pbr_...); pairs this computer from a recipe
#   PB_NAME                machine name
#   PB_VERSION             install this release (like 2026.11.18.1) instead of the latest
#   PB_SERVER              https address of your own Paperboat server; without it, the one pb is built for
#   PB_REPO                owner/repo that publishes the releases
#
# Exit codes: 0 done, 1 a step failed (the message says which and what to do), 2 bad option or input;
# a failing pb command passes its own exit code through.
#
# House style for every Paperboat install script (this file, install.ps1, helper/deploy/install.sh): a header
# like this one; strict mode (set -eu; Set-StrictMode -Version Latest); the work wrapped in a function called
# on the last line, so a truncated `curl | sh` runs nothing (Tailscale scripts/installer.sh); one message
# style, `pb installer: <what failed>; <what to do>` on stderr through fail/usage_error (rustup-init.sh
# err/need_cmd); waits shown as live steps; HTTPS only, every download bounded in time and size; the
# temporary directory removed on every exit; no dead code and no compatibility paths.

# BEGIN step helpers
# Live progress for a waiting step, matching pb's own steps (cli/internal/hostruntimecmd/pair_step.go): on a
# terminal a spinner with the elapsed seconds, "  [⠙] Downloading Paperboat (12s)" (braille on a UTF-8 locale,
# | / - \ otherwise), ending "  [ok] ..." or "  [failed] ..."; off a terminal (piped, CI) the plain step line, a
# "  still waiting (Ns)" line every 5 s and "  ok (Ns)"/"  failed (Ns)", with no control characters. Only for
# steps that never prompt and set no variables (the command runs in the background). POSIX sh: dash, bash 3.2, zsh.
# PB_INSTALL_STEP_TTY and PB_INSTALL_STEP_EVERY exist for the installer's own tests.
step_setup() {
  step_tty=false
  if [ -t 2 ] && [ "${TERM:-dumb}" != dumb ]; then step_tty=true; fi
  case "${PB_INSTALL_STEP_TTY:-}" in 1) step_tty=true ;; 0) step_tty=false ;; esac
  step_every=${PB_INSTALL_STEP_EVERY:-5}
  step_locale=${LC_ALL:-${LC_CTYPE:-${LANG:-}}}
  case "$step_locale" in
    *[Uu][Tt][Ff]-8*|*[Uu][Tt][Ff]8*) step_frames="'⠋' '⠙' '⠹' '⠸' '⠼' '⠴' '⠦' '⠧' '⠇' '⠏'" ;;
    *) step_frames="'|' '/' '-' '\\'" ;;
  esac
}
step_frame() {
  # $1 = frame index; prints that frame without touching the caller's arguments.
  step_index=$1
  # eval splits the quoted list the same way in sh, dash, bash and zsh (zsh does not word-split $step_frames).
  ( eval "set -- $step_frames"; shift $(( step_index % $# )); printf '%s' "$1" ) 2>/dev/null || printf '|'
}
# Without date (a minimal image) the elapsed seconds stay 0 rather than failing the install.
step_now() { if command -v date >/dev/null 2>&1; then date +%s; else echo 0; fi; }
run_step() {
  step_label=$1
  shift
  step_start=$(step_now)
  # Without sleep (a minimal image) the step just waits; its start and end lines still print.
  step_mode=$step_tty
  command -v sleep >/dev/null 2>&1 || step_mode=none
  [ "$step_mode" = true ] || printf '%s...\n' "$step_label" >&2
  "$@" &
  step_pid=$!
  step_i=0
  step_last=0
  while [ "$step_mode" != none ] && kill -0 "$step_pid" 2>/dev/null; do
    step_elapsed=$(( $(step_now) - step_start ))
    if [ "$step_mode" = true ]; then
      printf '\r\033[2K  [%s] %s (%ds)' "$(step_frame "$step_i")" "$step_label" "$step_elapsed" >&2
      sleep 0.1 2>/dev/null || sleep 1
    else
      if [ $(( step_elapsed - step_last )) -ge "$step_every" ]; then
        printf '  still waiting (%ds)\n' "$step_elapsed" >&2
        step_last=$step_elapsed
      fi
      sleep 1
    fi
    step_i=$(( step_i + 1 ))
  done
  step_status=0
  wait "$step_pid" || step_status=$?
  step_elapsed=$(( $(step_now) - step_start ))
  if [ "$step_status" -eq 0 ]; then step_mark=ok; else step_mark=failed; fi
  if [ "$step_mode" = true ]; then
    printf '\r\033[2K  [%s] %s (%ds)\n' "$step_mark" "$step_label" "$step_elapsed" >&2
  else
    printf '  %s (%ds)\n' "$step_mark" "$step_elapsed" >&2
  fi
  return "$step_status"
}
# END step helpers

say() { printf '%s\n' "$*" >&2; }
fail() { say "pb installer: $*"; exit 1; }
usage_error() { say "pb installer: $*"; exit 2; }

# Keep a truncated curl | sh download from running a partial installation.
main() {
set -eu

repository=${PB_REPO:-pinksaucepasta/paperboat}
step_setup
# The release signing key (ssh-keygen -Y verify allowed_signers line); the private half is only in CI.
allowed_signers='paperboat-release namespaces="paperboat-release" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAonuBw7PaD+214NxAVb1UwkLzJYWq0VRmpbM2EXsBhg'
requested_version=${PB_VERSION:-latest}
setup=false
pair=false
join=true
no_setup=false
install_flags=
token=${PB_TOKEN:-}
token_file=
machine_name=${PB_NAME:-}
server_flags=
if [ -n "${PB_SERVER:-}" ]; then
  case ${PB_SERVER#https://} in "$PB_SERVER"|''|*[!][A-Za-z0-9.:-]*) usage_error "PB_SERVER must be an https address with only a host and port" ;; esac
  server_flags="--server $PB_SERVER"
fi
ssh_port=
unset PB_TOKEN || true
[ -z "$token" ] || pair=true
case $repository in */*) ;; *) usage_error "PB_REPO must look like owner/repo" ;; esac
case /$repository/ in *//*|*/./*|*/../*|*[!A-Za-z0-9_./-]*) usage_error "PB_REPO must look like owner/repo" ;; esac
case $repository in */*/*) usage_error "PB_REPO must look like owner/repo" ;; esac
# PB_RECIPE pairs this computer from a recipe token. It refuses at once, before anything is installed, when
# the value is not a recipe token (PLAN F26).
recipe=false
if [ -n "${PB_RECIPE:-}" ]; then
  recipe=true join=false
  case $PB_RECIPE in
    pbr_*) [ "${#PB_RECIPE}" -eq 67 ] ;;
    *) false ;;
  esac || usage_error "PB_RECIPE is not a recipe token. A token starts with pbr_ and is 67 characters; this value is ${#PB_RECIPE}. Copy it again from where you saved it."
fi

usage() { cat <<'EOF'
Install the current Paperboat release.

Usage: install.sh [options]
  --version VERSION             Install this release instead of the latest
  --setup                       Run pb setup after installation
  --pair                        Run pb pair after installation
  --enrollment-token TOKEN      Use a dashboard-issued pairing token
  --enrollment-token-file FILE  Read a pairing token from an absolute file
  --name NAME                   Set the machine name during setup or pairing
  --ssh-port PORT               Existing SSH port used by managed SSH
  --no-setup                    Install only; do not add this computer to your account
  --no-menu-bar                 Leave out the menu bar app (installed where a desktop exists)
  -h, --help                    Show this help
EOF
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version|--enrollment-token|--enrollment-token-file|--name|--ssh-port)
      [ "$#" -ge 2 ] || usage_error "$1 requires a value"
      case "$1" in
        --version) requested_version=$2 ;;
        --enrollment-token) token=$2; pair=true ;;
        --enrollment-token-file) token_file=$2; pair=true ;;
        --name) machine_name=$2 ;;
        --ssh-port) ssh_port=$2 ;;
      esac
      shift 2 ;;
    --setup) setup=true; shift ;;
    --pair) pair=true; shift ;;
    --no-setup) setup=false; pair=false; join=false; no_setup=true; shift ;;
    --no-menu-bar) install_flags=--no-menu-bar; shift ;;
    -h|--help) usage; exit 0 ;;
    *) say "pb installer: unknown option: $1"; usage >&2; exit 2 ;;
  esac
done

[ "$setup" != true ] || [ "$pair" != true ] || usage_error "use either --setup or --pair"
[ "$recipe" != true ] || { [ "$setup" != true ] && [ "$pair" != true ]; } || usage_error "a recipe install pairs from PB_RECIPE; drop --setup, --pair and enrollment tokens"
if [ "$setup" = true ] || [ "$pair" = true ]; then join=false; fi
[ -z "$token" ] || [ -z "$token_file" ] || usage_error "use only one enrollment token source"
[ "$pair" != true ] || [ -n "$token" ] || [ -n "$token_file" ] || usage_error "--pair requires --enrollment-token or --enrollment-token-file"
[ -z "$ssh_port" ] || [ "$setup" = true ] || [ "$pair" = true ] || usage_error "--ssh-port requires --setup or --pair"

case $(uname -s) in Darwin) os=darwin ;; Linux) os=linux ;; *) fail "only macOS and Linux are supported" ;; esac
# Under sudo on macOS pb runs as the user who ran sudo: that user is the operator account the install records.
mac_user=
if [ "$os" = darwin ] && [ "$(id -u)" -eq 0 ]; then
  case ${SUDO_USER:-} in ''|root) ;; *) [ "$(id -u "$SUDO_USER" 2>/dev/null || echo 0)" = 0 ] || mac_user=$SUDO_USER ;; esac
fi
case $(uname -m) in x86_64|amd64) arch=amd64 ;; arm64|aarch64) arch=arm64 ;; *) fail "unsupported architecture: $(uname -m)" ;; esac
[ "$os" != darwin ] || [ "$arch" = arm64 ] || fail "macOS releases support arm64"


# TMPDIR may end in "/" (macOS) or repeat slashes: pb rejects a token file path that is not clean, so use the resolved directory.
tmp_root=${TMPDIR:-/tmp}
temporary=$(mktemp -d "${tmp_root%/}/paperboat-install.XXXXXX")
temporary=$(cd "$temporary" && pwd -P)
# macOS sh keeps a leading "//" (POSIX leaves it implementation-defined) when TMPDIR starts with two slashes.
temporary=/${temporary#"${temporary%%[!/]*}"}
cleanup() { rm -rf -- "$temporary"; }
trap cleanup EXIT HUP INT TERM
# Run as root, a token file is used only if root or the sudo-invoking user owns it, nobody else can change it, and
# nobody else can swap it in its folder (a folder others can write must be sticky): another local account must not
# be able to plant a token that enrolls this machine into their account.
writable_by_others() { case "$1" in *[2367]? | *[2367]) return 0 ;; *) return 1 ;; esac; }
if [ -n "$token_file" ] && [ "$(id -u)" = 0 ]; then
  if [ "$os" = darwin ]; then
    # BSD stat; %Mp%Lp keeps the sticky bit. /tmp is a link on macOS, so the folder is followed.
    token_owner=$(/usr/bin/stat -f '%u' "$token_file" 2>/dev/null) || token_owner=
    token_mode=$(/usr/bin/stat -f '%Mp%Lp' "$token_file" 2>/dev/null) || token_mode=
    token_dir_mode=$(/usr/bin/stat -L -f '%Mp%Lp' "$(dirname -- "$token_file")" 2>/dev/null) || token_dir_mode=
  else
    token_owner=$(stat -c '%u' "$token_file" 2>/dev/null) || token_owner=
    token_mode=$(stat -c '%a' "$token_file" 2>/dev/null) || token_mode=
    token_dir_mode=$(stat -c '%a' "$(dirname -- "$token_file")" 2>/dev/null) || token_dir_mode=
  fi
  token_trusted=false
  if [ ! -L "$token_file" ] && [ -f "$token_file" ] && { [ "$token_owner" = 0 ] || { [ -n "${SUDO_UID:-}" ] && [ "$token_owner" = "$SUDO_UID" ]; }; }; then
    case "$token_mode$token_dir_mode" in *[!0-7]*) ;; *)
      if [ ${#token_mode} -ge 3 ] && [ ${#token_dir_mode} -ge 3 ] && ! writable_by_others "$token_mode"; then
        case "$token_dir_mode" in
          [1357]???) token_trusted=true ;;
          *) writable_by_others "$token_dir_mode" || token_trusted=true ;;
        esac
      fi ;;
    esac
  fi
  if [ "$token_trusted" != true ]; then
    say "Ignoring $token_file: run as root, it must be owned by root or by you, and neither it nor its folder writable by others; signing in instead."
    token_file=
    pair=false
    [ "$setup" = true ] || [ "$no_setup" = true ] || join=true
  fi
fi
if [ "$pair" = true ]; then
  staged_token_file="$temporary/enrollment-token"
  if [ -n "$token_file" ]; then
    case "$token_file" in /*) ;; *) usage_error "--enrollment-token-file must be absolute" ;; esac
    if [ ! -f "$token_file" ] || [ ! -r "$token_file" ]; then usage_error "enrollment token file must be a readable file"; fi
    token_size=$(wc -c < "$token_file" | tr -d ' ')
    [ "$token_size" -le 512 ] || usage_error "enrollment token file is too large"
    token=$(cat "$token_file")
  fi
  if [ -z "$token" ] || [ "${#token}" -gt 512 ]; then usage_error "enrollment token is invalid"; fi
  (umask 077 && printf '%s' "$token" > "$staged_token_file")
  token_file=$staged_token_file
  token=
fi
asset="pb-${os}-${arch}"
# Verifying the release signature needs ssh-keygen (always present on macOS). A missing one is installed with the
# system package manager, as NetBird's and Tailscale's installers install gnupg: the package manager is found with
# `command -v` in NetBird's order (release_files/install.sh, apt-get, dnf, yum, ...) and the root helper the same
# way NetBird finds it (sudo, else doas, unless already root; release_files/install.sh lines 25-30).
SUDO=
if command -v sudo >/dev/null 2>&1 && [ "$(id -u)" -ne 0 ]; then SUDO=sudo
elif command -v doas >/dev/null 2>&1 && [ "$(id -u)" -ne 0 ]; then SUDO=doas; fi
# install_packages installs prerequisites with the system package manager, as Tailscale's installer does for its
# own tools (scripts/installer.sh). Arguments are "debian-name:rpm-name:apk-name:pacman-name:zypper-name" specs.
apt_updated=false
install_packages() {
  [ "$(id -u)" -eq 0 ] || [ -n "$SUDO" ] || return 1
  for spec in "$@"; do
    deb=${spec%%:*}; rest=${spec#*:}; rpm=${rest%%:*}; rest=${rest#*:}; apk=${rest%%:*}; rest=${rest#*:}; pac=${rest%%:*}; zyp=${rest#*:}
    if command -v apt-get >/dev/null 2>&1; then
      # Tailscale (scripts/installer.sh 545-548) and NetBird (add_apt_repo) both run apt-get update before the install.
      if [ "$apt_updated" = false ]; then $SUDO apt-get update -qq || return 1; apt_updated=true; fi
      $SUDO env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq "$deb" >/dev/null || return 1
    elif command -v dnf >/dev/null 2>&1; then $SUDO dnf install -y "$rpm" || return 1
    elif command -v yum >/dev/null 2>&1; then $SUDO yum install -y "$rpm" || return 1
    elif command -v apk >/dev/null 2>&1; then $SUDO apk add --no-cache "$apk" || return 1
    elif command -v pacman >/dev/null 2>&1; then $SUDO pacman -S --noconfirm "$pac" || return 1
    elif command -v zypper >/dev/null 2>&1; then $SUDO zypper --non-interactive install "$zyp" || return 1
    else return 1; fi
  done
}
# admin_ready asks for the sudo password up front, on its own line, so a step spinner never draws over the prompt.
# It fails when the root helper would still prompt mid-step (doas has no -v); the caller then runs without a spinner.
admin_ready() {
  # Under sudo on macOS pb works as that user and asks for administrator approval as them.
  if [ -n "$mac_user" ]; then
    sudo -u "$mac_user" sudo -n true 2>/dev/null && return 0
    sudo -u "$mac_user" sudo -v && sudo -u "$mac_user" sudo -n true 2>/dev/null
    return
  fi
  [ -n "$SUDO" ] || return 0
  [ "$SUDO" = sudo ] || return 1
  sudo -n true 2>/dev/null && return 0
  sudo -v && sudo -n true 2>/dev/null
}
# packages_step installs packages as a live step (spinner, then [ok] or [failed]); the package manager's output goes
# to a log that is shown only when the install fails.
packages_step() {
  step_title=$1
  shift
  if admin_ready; then
    run_step "$step_title" install_packages_logged "$@" || { tail -n 20 "$temporary/packages.log" >&2 2>/dev/null; return 1; }
  else
    install_packages "$@"
  fi
}
# run_plain runs a step whose helper may still prompt (no spinner over the prompt): its label, then the command.
run_plain() { printf '%s...\n' "$1" >&2; shift; "$@"; }
install_packages_logged() { install_packages "$@" > "$temporary/packages.log" 2>&1; }
install_ssh_keygen() {
  say "pb installer: ssh-keygen is missing; installing OpenSSH to verify the release signature"
  packages_step "Installing OpenSSH" openssh-client:openssh:openssh-keygen:openssh:openssh
}
# Downloads need curl and the CA bundle (a stock slim image may have neither when this script came by wget or a copy).
ca_bundle_present() {
  for f in /etc/ssl/certs/ca-certificates.crt /etc/pki/tls/certs/ca-bundle.crt /etc/ssl/ca-bundle.pem /etc/ssl/cert.pem; do [ -s "$f" ] && return 0; done
  return 1
}
if [ "$os" = linux ] && { ! command -v curl >/dev/null 2>&1 || ! ca_bundle_present; }; then
  say "pb installer: installing curl and CA certificates to download the release"
  packages_step "Installing curl and CA certificates" ca-certificates:ca-certificates:ca-certificates:ca-certificates:ca-certificates curl:curl:curl:curl:curl || true
fi
# Tailscale's installer (scripts/installer.sh 399-407) stops the same way when its download tool is still missing.
command -v curl >/dev/null 2>&1 || fail "curl is missing. Install curl and run the installer again."
download() { curl --fail --location --show-error --silent --connect-timeout 15 --max-time "$2" --max-filesize "$3" --proto '=https' --proto-redir '=https' "$1" -o "$4"; }
# The newest release is the one GitHub marks Latest (set only after the release is fully published).
if [ "$requested_version" = latest ]; then
  latest_url=$(run_step "Finding the latest Paperboat release" curl --silent --show-error --location --head --connect-timeout 15 --max-time 60 --proto '=https' --proto-redir '=https' -o /dev/null -w '%{url_effective}' "https://github.com/$repository/releases/latest") || fail "could not reach GitHub to find the latest release; check your network and rerun"
  case $latest_url in */releases/tag/*) version=${latest_url##*/} ;; *) fail "$repository has no published release yet" ;; esac
else
  version=$requested_version
fi
case $version in 20[0-9][0-9].[0-9][0-9].[0-9][0-9].*) ;; *) fail "$version is not a release version like 2026.11.18.1" ;; esac
case ${version#????.??.??.} in 0) ;; ''|0*|*[!0123456789]*) fail "$version is not a release version like 2026.11.18.1" ;; esac
release_url="https://github.com/$repository/releases/download/$version"
echo "Installing Paperboat $version for $os/$arch" >&2
# SHA256SUMS carries the release signature only when its first line names this version, so a signed file from
# another release cannot be replayed here.
download_sums() {
  download "$release_url/SHA256SUMS" 60 1048576 "$temporary/SHA256SUMS" || { say "pb installer: could not download SHA256SUMS for $version; check the version and your network"; return 1; }
  download "$release_url/SHA256SUMS.sig" 60 65536 "$temporary/SHA256SUMS.sig" || { say "pb installer: could not download SHA256SUMS.sig for $version"; return 1; }
}
run_step "Downloading the signed checksums of release $version" download_sums || exit 1
signature_with_ssh_keygen() {
  printf '%s\n' "$allowed_signers" > "$temporary/allowed_signers"
  ssh-keygen -Y verify -f "$temporary/allowed_signers" -I paperboat-release -n paperboat-release -s "$temporary/SHA256SUMS.sig" < "$temporary/SHA256SUMS" > /dev/null 2>&1
}
# The same check without ssh-keygen, which a container run as an ordinary user cannot install, and which refuses to run
# for a user id without an account (docker run --user). Nothing in the signature file is trusted: the signed text
# (OpenSSH PROTOCOL.sshsig) and the key are built here, and only the 64 signature bytes at its end are read from it.
signature_with_openssl() {
  printf '%s\n' "${allowed_signers##* }" | openssl base64 -d -A > "$temporary/key.raw" &&
    { printf '\060\052\060\005\006\003\053\145\160\003\041\000' && tail -c 32 "$temporary/key.raw"; } > "$temporary/signer.der" &&
    sed '/^-----/d' "$temporary/SHA256SUMS.sig" > "$temporary/signature.base64" &&
    openssl base64 -d -in "$temporary/signature.base64" -out "$temporary/signature.blob" &&
    tail -c 64 "$temporary/signature.blob" > "$temporary/signature.raw" &&
    openssl dgst -sha512 -binary -out "$temporary/sums.sha512" "$temporary/SHA256SUMS" &&
    { printf 'SSHSIG\000\000\000\021paperboat-release\000\000\000\000\000\000\000\006sha512\000\000\000\100' && cat "$temporary/sums.sha512"; } > "$temporary/signed.raw" &&
    openssl pkeyutl -verify -pubin -keyform DER -inkey "$temporary/signer.der" -rawin -in "$temporary/signed.raw" -sigfile "$temporary/signature.raw"
}
can_use_openssl() { command -v openssl >/dev/null 2>&1 && command -v tail >/dev/null 2>&1; }
if ! command -v ssh-keygen >/dev/null 2>&1; then
  if [ "$(id -u)" -ne 0 ] && [ -z "$SUDO" ] && can_use_openssl; then :
  else install_ssh_keygen || can_use_openssl || fail "ssh-keygen is required to verify the release signature and could not be installed here; install OpenSSH (openssh-client) and rerun"; fi
fi
signature_with_ssh_keygen || { can_use_openssl && signature_with_openssl > /dev/null 2>&1; } || fail "the release signature on SHA256SUMS is not valid, or neither ssh-keygen (OpenSSH 8.0 or newer) nor openssl (3.0 or newer) can check it here; nothing was installed"
[ "$(sed -n 1p "$temporary/SHA256SUMS")" = "# paperboat-release $version" ] || fail "SHA256SUMS is signed for a different release than $version"
product_sha=$(awk -v a="$asset" '$2 == a { print $1; n++ } END { if (n != 1) exit 1 }' "$temporary/SHA256SUMS") || fail "SHA256SUMS does not list $asset exactly once"
[ "${#product_sha}" -eq 64 ] || fail "published product digest is invalid"
case "$product_sha" in *[!0123456789abcdef]*) fail "published product digest is invalid" ;; esac
product_file="$temporary/$asset"
run_step "Downloading Paperboat $version" download "$release_url/$asset" 300 536870912 "$product_file"
if command -v shasum >/dev/null 2>&1; then actual_sha=$(shasum -a 256 "$product_file" | awk '{print $1}');
elif command -v sha256sum >/dev/null 2>&1; then actual_sha=$(sha256sum "$product_file" | awk '{print $1}');
elif command -v openssl >/dev/null 2>&1; then actual_sha=$(openssl dgst -sha256 "$product_file" | awk '{print $NF}');
else fail "shasum, sha256sum, or openssl is required"; fi
[ "$actual_sha" = "$product_sha" ] || fail "the downloaded pb does not match its signed checksum; nothing was installed. Run the installer again."

chmod 0755 "$product_file"
installer_pb=$product_file
# Under sudo on macOS pb runs itself as that user: it must reach the staged binary (kept root-owned, as verified) and
# own the staged token file (owner-only check).
if [ -n "$mac_user" ]; then
  chmod 0711 "$temporary"
  [ "$pair" != true ] || chown "$mac_user" "$staged_token_file"
fi

# Linux without systemd (a container): pb install only places the binary, and pb pair (with a token) or pb login
# starts the user's daemon and `pb daemon --foreground` detached, as that user (root included). A reset would stop and remove a service this machine cannot have.
# pb_error_field FILE KEY prints error.KEY of a failed `pb ... --json` result: only "message" (pb's user-facing
# words, never a secret) or "support_reference". error.cause, which can carry a privileged step's details, is never read.
pb_error_field() {
  if [ "$os" = darwin ] && [ -x /usr/bin/plutil ]; then
    /usr/bin/plutil -extract "error.$2" raw -o - "$1" 2>/dev/null || true
  else
    # POSIX sh only (no python3/jq on stock Debian/Ubuntu/Alpine): the unescaped prefix of error.KEY.
    sed -n "1s/^{\\(\"schema_version\":\"[0-9A-Za-z._-]*\",\\)\\{0,1\\}\"ok\":false,.*\"$2\":\"\\([^\"\\\\]*\\).*\$/\\2/p" "$1" 2>/dev/null | head -n 1 || true
  fi
}

# pb_json_data_field FILE KEY KIND reads data.KEY from pb's compact one-line `--json` success envelope with POSIX
# tools only. It is strict: a single line, ok:true, KEY exactly once, and a value of KIND ("path": an absolute path of
# [A-Za-z0-9 /._+@~-] with no escapes; "bool": true or false). Anything else fails rather than guessing.
pb_json_data_field() {
  [ "$(wc -l < "$1" | tr -d ' ')" = 1 ] || return 1
  grep -q '^{\("schema_version":"[0-9A-Za-z._-]*",\)\{0,1\}"ok":true,"data":{.*}}$' "$1" || return 1
  [ "$(grep -o "\"$2\":" "$1" | wc -l | tr -d ' ')" = 1 ] || return 1
  case $3 in
    path) value=$(sed -n "s/^.*[{,]\"$2\":\"\(\/[A-Za-z0-9 \/._+@~-]*\)\"[,}].*\$/\1/p" "$1") ;;
    bool) value=$(sed -n -e "s/^.*[{,]\"$2\":\(true\)[,}].*\$/\1/p" -e "s/^.*[{,]\"$2\":\(false\)[,}].*\$/\1/p" "$1") ;;
    *) return 1 ;;
  esac
  [ -n "$value" ] || return 1
  printf '%s\n' "$value"
}

no_systemd=false
if [ "$os" = linux ] && [ ! -d /run/systemd/system ]; then no_systemd=true; fi

if [ "$pair" = true ] && [ "$no_systemd" = false ]; then
  # Any sudo password is asked before the step spins (admin_ready); without sudo -v the reset runs without a spinner.
  if admin_ready; then reset_step=run_step; else reset_step=run_plain; fi
  "$reset_step" "Clearing the previous Paperboat setup" "$installer_pb" reset --yes --enrollment-token-file "$token_file" --json > "$temporary/reset.json" || {
    status=$?
    # pb's user-facing error message (never a secret) names why reset failed; the token stays in its file.
    reason=$(pb_error_field "$temporary/reset.json" message)
    say "pb installer: pb reset failed${reason:+: $reason}; rerun this installer to retry machine enrollment"
    exit "$status"
  }
  if [ "$os" = darwin ] && [ -x /usr/bin/plutil ]; then
    resume=$(/usr/bin/plutil -extract data.resume raw -o - "$temporary/reset.json")
    resume_executable=$(/usr/bin/plutil -extract data.executable raw -o - "$temporary/reset.json")
  else
    resume=$(pb_json_data_field "$temporary/reset.json" resume bool) || fail "pb reset returned an unexpected answer; run the installer again"
    if [ "$resume" = true ]; then
      resume_executable=$(pb_json_data_field "$temporary/reset.json" executable path) || fail "reset returned invalid executable JSON"
    else
      resume_executable=
    fi
  fi
else
  resume=false
  resume_executable=
fi

if [ "$resume" = true ]; then
  if [ -n "$resume_executable" ]; then
    case "$resume_executable" in /*) ;; *) fail "reset returned a non-absolute resume executable" ;; esac
    [ -x "$resume_executable" ] || fail "reset returned an unavailable resume executable"
    target=$resume_executable
  else
    target=$installer_pb
  fi
else
  install_result="$temporary/install.json"
  echo "Installing the pb command..." >&2
  # pb install escalates its own privileged steps (sudo, or root already) and installs /usr/local/bin/pb; in user mode
  # (no systemd, no system install, not root) it needs no administrator and installs ~/.local/bin/pb.
  # shellcheck disable=SC2086 # install_flags is empty or one word, server_flags empty or two
  "$installer_pb" install --json $install_flags $server_flags > "$install_result" || {
    status=$?
    reason=$(pb_error_field "$install_result" message)
    reference=$(pb_error_field "$install_result" support_reference)
    # pb install printed its refusal of a recipe install without root or passwordless sudo, which says what to do (L30).
    case $reason in "Installing needs root or passwordless sudo"*) exit "$status" ;; esac
    # pb's own message names the failed step and what to do; its support reference lets support find the report.
    say "pb installer: pb install failed: ${reason:-rerun this installer and approve administrator access when prompted}${reference:+ (support reference: $reference)}"
    exit "$status"
  }
  if [ "$os" = darwin ] && [ -x /usr/bin/plutil ]; then
    target=$(/usr/bin/plutil -extract data.executable raw -o - "$install_result")
  else
    target=$(pb_json_data_field "$install_result" executable path) || fail "pb install returned an unexpected answer; run the installer again"
  fi
fi
case "$target" in /*) ;; *) fail "install returned a non-absolute executable path" ;; esac
[ -x "$target" ] || fail "installed executable is unavailable at $target"
[ "$resume" = true ] || echo "Installed pb to $target" >&2

# shellcheck disable=SC2086 # empty or two words
set -- $server_flags
[ -z "$machine_name" ] || set -- "$@" --name "$machine_name"
if [ "$recipe" = true ]; then
  # pb pair reads PB_RECIPE; an already paired machine is left as it is.
  "$target" pair "$@"
elif [ "$pair" = true ]; then
  [ -z "$token_file" ] || set -- "$@" --enrollment-token-file "$token_file"
  [ -z "$ssh_port" ] || set -- "$@" --ssh-port "$ssh_port"
  "$target" pair "$@"
elif [ "$setup" = true ]; then
  [ -z "$ssh_port" ] || set -- "$@" --ssh-port "$ssh_port"
  "$target" setup "$@"
elif [ "$join" = true ] && [ "$no_systemd" = true ] && [ "$(id -u)" != 0 ] && ! (: < /dev/tty) 2>/dev/null; then
  # Non-root without systemd and without a terminal (docker run without -t, CI): a browser sign-in would wait for
  # a link nobody can see. Print the step instead of blocking; pb login starts the user daemon when run.
  echo "Next: pair with a machine token (pb machine add, or the console):" >&2
  echo "  $target pair --enrollment-token-file <file>${server_flags:+ $server_flags}" >&2
  echo "or sign in from a terminal (for a container: docker exec -it <container> sh): $target login${server_flags:+ $server_flags}" >&2
elif [ "$join" = true ]; then
  # No token: continue into the browser approval, which adds this computer to the account. Without systemd (a
  # container) it starts this user's daemon and pb daemon --foreground detached after the approval.
  # shellcheck disable=SC2086 # empty or two words
  "$target" login $server_flags
else
  "$target" --version
fi
}

main "$@"
