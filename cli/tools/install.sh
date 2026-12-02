#!/bin/sh
# The fixed Paperboat installer: one file for every release. It finds the latest GitHub release, downloads
# the binary with the release's SHA256SUMS and SHA256SUMS.sig, verifies the signature with the key embedded
# below, and only then trusts the hashes. No Paperboat server is involved. Environment (all optional):
#   PB_TOKEN    machine enrollment token from the console (Add machine)
#   PB_RECIPE   recipe token: pair this computer from a recipe instead
#   PB_NAME     machine name        PB_VERSION  install this release instead of the latest
#   PB_REPO     owner/repo that publishes the releases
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

# Keep a truncated curl | sh download from running a partial installation.
main() {
set -eu

repository=${PB_REPO:-pinksaucepasta/paperboat}
step_setup
# The release signing key (ssh-keygen -Y verify allowed_signers line); the private half is only in CI.
allowed_signers='paperboat-release namespaces="paperboat-release" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAonuBw7PaD+214NxAVb1UwkLzJYWq0VRmpbM2EXsBhg'
requested_version=${PB_VERSION:-latest}
# Root installs go to /usr/local/bin like pb install's own root layout (and Tailscale's): a root home is 0700, so
# the unprivileged runtime user that pb daemon --foreground re-executes as could not run a binary under /root.
if [ "$(id -u)" = 0 ]; then default_install_dir=/usr/local/bin; else default_install_dir="${HOME}/.local/bin"; fi
install_dir=${PAPERBOAT_INSTALL_DIR:-"$default_install_dir"}
install_dir_requested=false
setup=false
pair=false
join=true
token=${PB_TOKEN:-}
token_file=
machine_name=${PB_NAME:-}
ssh_port=
recovery_output=
unset PB_TOKEN || true
[ -z "$token" ] || pair=true
case $repository in */*) ;; *) echo "pb installer: PB_REPO must look like owner/repo" >&2; exit 2 ;; esac
case /$repository/ in *//*|*/./*|*/../*|*[!A-Za-z0-9_./-]*) echo "pb installer: PB_REPO must look like owner/repo" >&2; exit 2 ;; esac
case $repository in */*/*) echo "pb installer: PB_REPO must look like owner/repo" >&2; exit 2 ;; esac
# PB_RECIPE pairs this computer from a recipe token. It refuses at once, before anything is installed, when
# the value is not a recipe token (PLAN F26).
recipe=false
if [ -n "${PB_RECIPE:-}" ]; then
  recipe=true join=false
  case $PB_RECIPE in
    pbr_*) [ "${#PB_RECIPE}" -eq 67 ] || recipe_bad=true ;;
    *) recipe_bad=true ;;
  esac
  if [ "${recipe_bad:-false}" = true ]; then
    echo "Paperboat: PB_RECIPE is not a recipe token. A token starts with pbr_ and is 67 characters; this value is ${#PB_RECIPE}. Copy it again from where you saved it." >&2
    exit 2
  fi
fi

usage() { cat <<'EOF'
Install the current Paperboat release.

Usage: install.sh [options]
  --version VERSION             Install this release instead of the latest
  --install-dir DIRECTORY       Install Linux pb here (default: ~/.local/bin; /usr/local/bin as root)
  --setup                       Run pb setup after installation
  --pair                        Run pb pair after installation
  --enrollment-token TOKEN      Use a dashboard-issued pairing token
  --enrollment-token-file FILE  Read a pairing token from an absolute file
  --name NAME                   Set the machine name during setup or pairing
  --ssh-port PORT               Existing SSH port used by managed SSH
  --recovery-output FILE        Save the recovery key during setup
  --no-setup                    Install only; do not add this computer to your account
  --no-modify-path              Do not add pb's directory to shell startup files (also PB_NO_MODIFY_PATH=1)
  -h, --help                    Show this help
EOF
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version|--install-dir|--enrollment-token|--enrollment-token-file|--name|--ssh-port|--recovery-output)
      [ "$#" -ge 2 ] || { echo "pb installer: $1 requires a value" >&2; exit 2; }
      case "$1" in
        --version) requested_version=$2 ;;
        --install-dir) install_dir=$2; install_dir_requested=true ;;
        --enrollment-token) token=$2; pair=true ;;
        --enrollment-token-file) token_file=$2; pair=true ;;
        --name) machine_name=$2 ;;
        --ssh-port) ssh_port=$2 ;;
        --recovery-output) recovery_output=$2 ;;
      esac
      shift 2 ;;
    --setup) setup=true; shift ;;
    --pair) pair=true; shift ;;
    --no-setup) setup=false; pair=false; join=false; shift ;;
    --no-modify-path) PB_NO_MODIFY_PATH=1; export PB_NO_MODIFY_PATH; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "pb installer: unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

[ "$setup" != true ] || [ "$pair" != true ] || { echo "pb installer: use either --setup or --pair" >&2; exit 2; }
[ "$recipe" != true ] || { [ "$setup" != true ] && [ "$pair" != true ]; } || { echo "pb installer: a recipe install pairs from PB_RECIPE; drop --setup, --pair and enrollment tokens" >&2; exit 2; }
if [ "$setup" = true ] || [ "$pair" = true ]; then join=false; fi
[ -z "$token" ] || [ -z "$token_file" ] || { echo "pb installer: use only one enrollment token source" >&2; exit 2; }
[ "$pair" != true ] || [ -n "$token" ] || [ -n "$token_file" ] || { echo "pb installer: --pair requires --enrollment-token or --enrollment-token-file" >&2; exit 2; }
[ -z "$ssh_port" ] || [ "$setup" = true ] || [ "$pair" = true ] || { echo "pb installer: --ssh-port requires --setup or --pair" >&2; exit 2; }
[ -z "$recovery_output" ] || [ "$setup" = true ] || { echo "pb installer: --recovery-output requires --setup" >&2; exit 2; }

case $(uname -s) in Darwin) os=darwin ;; Linux) os=linux ;; *) echo "pb installer: only macOS and Linux are supported" >&2; exit 1 ;; esac
if [ "$os" = darwin ] && [ "$(id -u)" -eq 0 ]; then
  echo "On macOS, Paperboat installs for your own user, not root. Run \`pb install\`, \`pb pair\` and \`pb update\` (or the install command) as your normal macOS user without sudo; it asks for administrator approval when it needs it." >&2
  exit 1
fi
case $(uname -m) in x86_64|amd64) arch=amd64 ;; arm64|aarch64) arch=arm64 ;; *) echo "pb installer: unsupported architecture: $(uname -m)" >&2; exit 1 ;; esac
[ "$os" != darwin ] || [ "$arch" = arm64 ] || { echo "pb installer: macOS releases support arm64" >&2; exit 1; }


# TMPDIR may end in "/" (macOS) or repeat slashes: pb rejects a token file path that is not clean, so use the resolved directory.
tmp_root=${TMPDIR:-/tmp}
temporary=$(mktemp -d "${tmp_root%/}/paperboat-install.XXXXXX")
temporary=$(cd "$temporary" && pwd -P)
# macOS sh keeps a leading "//" (POSIX leaves it implementation-defined) when TMPDIR starts with two slashes.
temporary=/${temporary#"${temporary%%[!/]*}"}
cleanup() { rm -rf -- "$temporary"; }
trap cleanup EXIT HUP INT TERM
if [ "$pair" = true ]; then
  staged_token_file="$temporary/enrollment-token"
  if [ -n "$token_file" ]; then
    case "$token_file" in /*) ;; *) echo "pb installer: --enrollment-token-file must be absolute" >&2; exit 2 ;; esac
    [ -f "$token_file" ] && [ ! -L "$token_file" ] && [ -O "$token_file" ] || { echo "pb installer: enrollment token file must be a regular owner-owned file" >&2; exit 2; }
    if stat -f '%Lp' "$token_file" >/dev/null 2>&1; then token_mode=$(stat -f '%Lp' "$token_file"); else token_mode=$(stat -c '%a' "$token_file"); fi
    case "$token_mode" in *00) ;; *) echo "pb installer: enrollment token file must not grant group or other access" >&2; exit 2 ;; esac
    token_size=$(wc -c < "$token_file" | tr -d ' ')
    [ "$token_size" -le 512 ] || { echo "pb installer: enrollment token file is too large" >&2; exit 2; }
    token=$(cat "$token_file")
  fi
  [ -n "$token" ] && [ "${#token}" -le 512 ] || { echo "pb installer: enrollment token is invalid" >&2; exit 2; }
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
  echo "pb installer: ssh-keygen is missing; installing OpenSSH to verify the release signature" >&2
  packages_step "Installing OpenSSH" openssh-client:openssh:openssh-keygen:openssh:openssh
}
# Downloads need curl and the CA bundle (a stock slim image may have neither when this script came by wget or a copy).
ca_bundle_present() {
  for f in /etc/ssl/certs/ca-certificates.crt /etc/pki/tls/certs/ca-bundle.crt /etc/ssl/ca-bundle.pem /etc/ssl/cert.pem; do [ -s "$f" ] && return 0; done
  return 1
}
if [ "$os" = linux ] && { ! command -v curl >/dev/null 2>&1 || ! ca_bundle_present; }; then
  echo "pb installer: installing curl and CA certificates to download the release" >&2
  packages_step "Installing curl and CA certificates" ca-certificates:ca-certificates:ca-certificates:ca-certificates:ca-certificates curl:curl:curl:curl:curl || true
fi
# Tailscale's installer (scripts/installer.sh 399-407) stops the same way when its download tool is still missing.
command -v curl >/dev/null 2>&1 || { echo "The installer needs curl to download files." >&2; echo "Please install curl to proceed." >&2; exit 1; }
download() { curl --fail --location --show-error --silent --connect-timeout 15 --max-time "$2" --max-filesize "$3" --proto '=https' --proto-redir '=https' "$1" -o "$4"; }
# The newest release is the one GitHub marks Latest (set only after the release is fully published).
if [ "$requested_version" = latest ]; then
  latest_url=$(run_step "Finding the latest Paperboat release" curl --silent --show-error --location --head --connect-timeout 15 --max-time 60 --proto '=https' --proto-redir '=https' -o /dev/null -w '%{url_effective}' "https://github.com/$repository/releases/latest") || { echo "pb installer: could not reach GitHub to find the latest release; check your network and rerun" >&2; exit 1; }
  case $latest_url in */releases/tag/*) version=${latest_url##*/} ;; *) echo "pb installer: $repository has no published release yet" >&2; exit 1 ;; esac
else
  version=$requested_version
fi
case $version in 20[0-9][0-9].[0-9][0-9].[0-9][0-9].*) ;; *) echo "pb installer: $version is not a release version like 2026.11.18.1" >&2; exit 1 ;; esac
case ${version#????.??.??.} in 0) ;; ''|0*|*[!0123456789]*) echo "pb installer: $version is not a release version like 2026.11.18.1" >&2; exit 1 ;; esac
release_url="https://github.com/$repository/releases/download/$version"
echo "Installing Paperboat $version for $os/$arch" >&2
# SHA256SUMS carries the release signature only when its first line names this version, so a signed file from
# another release cannot be replayed here.
download_sums() {
  download "$release_url/SHA256SUMS" 60 1048576 "$temporary/SHA256SUMS" || { echo "pb installer: could not download SHA256SUMS for $version; check the version and your network" >&2; return 1; }
  download "$release_url/SHA256SUMS.sig" 60 65536 "$temporary/SHA256SUMS.sig" || { echo "pb installer: could not download SHA256SUMS.sig for $version" >&2; return 1; }
}
run_step "Downloading the signed checksums of release $version" download_sums || exit 1
command -v ssh-keygen >/dev/null 2>&1 || install_ssh_keygen || { echo "pb installer: ssh-keygen is required to verify the release signature and could not be installed here; install OpenSSH (openssh-client) and rerun" >&2; exit 1; }
command -v ssh-keygen >/dev/null 2>&1 || { echo "pb installer: ssh-keygen is still missing after installing OpenSSH" >&2; exit 1; }
printf '%s\n' "$allowed_signers" > "$temporary/allowed_signers"
ssh-keygen -Y verify -f "$temporary/allowed_signers" -I paperboat-release -n paperboat-release -s "$temporary/SHA256SUMS.sig" < "$temporary/SHA256SUMS" > /dev/null 2>&1 || { echo "pb installer: the release signature on SHA256SUMS is not valid (needs ssh-keygen from OpenSSH 8.0 or newer); nothing was installed" >&2; exit 1; }
[ "$(sed -n 1p "$temporary/SHA256SUMS")" = "# paperboat-release $version" ] || { echo "pb installer: SHA256SUMS is signed for a different release than $version" >&2; exit 1; }
product_sha=$(awk -v a="$asset" '$2 == a { print $1; n++ } END { if (n != 1) exit 1 }' "$temporary/SHA256SUMS") || { echo "pb installer: SHA256SUMS does not list $asset exactly once" >&2; exit 1; }
[ "${#product_sha}" -eq 64 ] || { echo 'pb installer: published product digest is invalid' >&2; exit 1; }
case "$product_sha" in *[!0123456789abcdef]*) echo 'pb installer: published product digest is invalid' >&2; exit 1 ;; esac
product_file="$temporary/$asset"
run_step "Downloading Paperboat $version" download "$release_url/$asset" 300 536870912 "$product_file"
if command -v shasum >/dev/null 2>&1; then actual_sha=$(shasum -a 256 "$product_file" | awk '{print $1}');
elif command -v sha256sum >/dev/null 2>&1; then actual_sha=$(sha256sum "$product_file" | awk '{print $1}');
elif command -v openssl >/dev/null 2>&1; then actual_sha=$(openssl dgst -sha256 "$product_file" | awk '{print $NF}');
else echo "pb installer: shasum, sha256sum, or openssl is required" >&2; exit 1; fi
[ "$actual_sha" = "$product_sha" ] || { echo "pb installer: product digest mismatch" >&2; exit 1; }

if [ "$os" = linux ]; then
  case "$install_dir" in /*) ;; *) echo "pb installer: --install-dir must be absolute" >&2; exit 2 ;; esac
else
  [ "$install_dir_requested" = false ] && [ -z "${PAPERBOAT_INSTALL_DIR:-}" ] || { echo "pb installer: --install-dir is not supported on macOS" >&2; exit 2; }
fi
chmod 0755 "$product_file"
installer_pb=$product_file

# Linux without systemd (a container): pb install only places the binary and pb pair prints how to run
# `pb daemon --foreground`. A reset would stop and remove a service this machine cannot have.
# pb_error_message prints the user-facing error.message (never a secret) of a failed `pb ... --json` result.
pb_error_message() {
  if [ "$os" = darwin ] && [ -x /usr/bin/plutil ]; then
    /usr/bin/plutil -extract error.message raw -o - "$1" 2>/dev/null || true
  else
    # POSIX sh only (no python3/jq on stock Debian/Ubuntu/Alpine): the unescaped prefix of error.message.
    sed -n '1s/^{\("schema_version":"[0-9A-Za-z._-]*",\)\{0,1\}"ok":false,.*"message":"\([^"\\]*\).*$/\2/p' "$1" 2>/dev/null | head -n 1 || true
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
  host=$(hostname)
  [ -n "$host" ] || { echo "pb installer: could not resolve this machine hostname" >&2; exit 1; }
  # Any sudo password is asked before the step spins (admin_ready); without sudo -v the reset runs without a spinner.
  if admin_ready; then reset_step=run_step; else reset_step=run_plain; fi
  "$reset_step" "Clearing the previous Paperboat setup" "$installer_pb" reset --confirmation 'RESET PAPERBOAT' --hostname "$host" --enrollment-token-file "$token_file" --json > "$temporary/reset.json" || {
    status=$?
    # pb's user-facing error message (never a secret) names why reset failed; the token stays in its file.
    reason=$(pb_error_message "$temporary/reset.json")
    echo "pb installer: pb reset failed${reason:+: $reason}; rerun this installer to retry machine enrollment" >&2
    exit "$status"
  }
  if [ "$os" = darwin ] && [ -x /usr/bin/plutil ]; then
    resume=$(/usr/bin/plutil -extract data.resume raw -o - "$temporary/reset.json")
    resume_executable=$(/usr/bin/plutil -extract data.executable raw -o - "$temporary/reset.json")
  else
    resume=$(pb_json_data_field "$temporary/reset.json" resume bool) || { echo "pb installer: reset returned invalid JSON" >&2; exit 1; }
    if [ "$resume" = true ]; then
      resume_executable=$(pb_json_data_field "$temporary/reset.json" executable path) || { echo "pb installer: reset returned invalid executable JSON" >&2; exit 1; }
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
    case "$resume_executable" in /*) ;; *) echo "pb installer: reset returned a non-absolute resume executable" >&2; exit 1 ;; esac
    [ -x "$resume_executable" ] || { echo "pb installer: reset returned an unavailable resume executable" >&2; exit 1; }
    target=$resume_executable
  else
    target=$installer_pb
  fi
else
  install_result="$temporary/install.json"
  echo "Installing the pb command..." >&2
  if [ "$os" = linux ]; then
    "$installer_pb" install --install-dir "$install_dir" --json > "$install_result"
  else
    "$installer_pb" install --json > "$install_result"
  fi || {
    status=$?
    # pb install printed its refusal of a recipe install without root or passwordless sudo, which says what to do
    # (L30); other install errors can carry captured privileged-step details, so they stay unprinted.
    case $(pb_error_message "$install_result") in "Installing needs root or passwordless sudo"*) exit "$status" ;; esac
    echo "pb installer: pb install failed; rerun this installer and approve administrator access when prompted" >&2
    exit "$status"
  }
  if [ --json = --print-executable ]; then
    [ "$(wc -l < "$install_result" | tr -d ' ')" = 1 ] || { echo "pb installer: install returned an unexpected result" >&2; exit 1; }
    target=$(cat "$install_result")
  elif [ "$os" = darwin ] && [ -x /usr/bin/plutil ]; then
    target=$(/usr/bin/plutil -extract data.executable raw -o - "$install_result")
  else
    target=$(pb_json_data_field "$install_result" executable path) || { echo "pb installer: install returned invalid JSON" >&2; exit 1; }
  fi
fi
case "$target" in /*) ;; *) echo "pb installer: install returned a non-absolute executable path" >&2; exit 1 ;; esac
[ -x "$target" ] || { echo "pb installer: installed executable is unavailable at $target" >&2; exit 1; }
[ "$resume" = true ] || echo "Installed pb to $target" >&2
# pb install added pb's directory to the shell startup files (unless PB_NO_MODIFY_PATH), so new terminals find pb;
# the shell that piped this installer cannot pick that up, so say how to use pb in it now.
target_dir=$(dirname "$target")
case ":${PATH}:" in
  *":${target_dir}:"*) ;;
  *)
    if [ -n "${PB_NO_MODIFY_PATH:-}" ] && [ "${PB_NO_MODIFY_PATH}" != 0 ]; then
      echo "pb is not on PATH (--no-modify-path). Run it as $target, or add $target_dir to PATH." >&2
    else
      echo "pb is on PATH in new terminals. To use it in this terminal now, run: export PATH=\"$target_dir:\$PATH\"" >&2
    fi ;;
esac

set --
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
  [ -z "$recovery_output" ] || set -- "$@" --recovery-output "$recovery_output"
  "$target" setup "$@"
elif [ "$join" = true ] && [ "$no_systemd" = true ] && [ "$(id -u)" != 0 ] && ! (: < /dev/tty) 2>/dev/null; then
  # Non-root without systemd and without a terminal (docker run without -t, CI): a browser sign-in would wait for
  # a link nobody can see. Print the step instead of blocking; pb login starts the user daemon when run.
  echo "Next: pair with a machine token (pb machine add, or the console):" >&2
  echo "  $target pair --enrollment-token-file <file>" >&2
  echo "or sign in from a terminal (for a container: docker exec -it <container> sh): $target login" >&2
elif [ "$join" = true ] && [ "$no_systemd" = true ] && [ "$(id -u)" = 0 ]; then
  # Root without systemd (a container): there is no service for a browser sign-in to start, so waiting on it would
  # only block until the link expires. The machine joins from the foreground daemon instead. Non-root continues into
  # pb login below, which starts the user's own detached daemon (no systemd needed).
  echo "Next: create a machine token with pb machine add (on a signed-in computer or the console), then run:" >&2
  echo "  PAPERBOAT_ENROLLMENT_CREDENTIAL=<token> $target daemon --foreground" >&2
elif [ "$join" = true ]; then
  # No token: continue into the browser approval, which adds this computer to the account.
  "$target" login
else
  "$target" --version
fi
}

main "$@"
