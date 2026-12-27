#!/bin/sh
# Paperboat self-host installer for Linux: installs pbh. On a new machine pbh then asks what to set up; with an install command it adds
# the machine to the region or the Paperboat the command was made for.
#
# Finds the newest `selfhost-<version>` GitHub release (or PB_VERSION), downloads the package for this CPU
# with that release's SHA256SUMS and SHA256SUMS.sig, verifies the signature with the release key below, and
# only then checks the package hash. Installs Docker Engine from Docker's apt repository when it is missing.
# A failed install restores the previous pbh, image configuration and service.
#
# Usage:
#   curl -fsSL <installer address>/selfhost | PAPERBOAT_JOIN=<token> sh -s -- --api <server>  (Add node in the console, or Add node in
#                                                      the admin panel, gives this command)
#   curl -fsSL <installer address>/selfhost | sh      (a new machine, or one whose setup was not finished: asks what to set up;
#                                                      an existing relay or edge is upgraded)
#
# Environment (all optional):
#   PB_VERSION  install this self-host version (like 2026.11.18.1) instead of the newest
#   PB_REPO     owner/repo that publishes the releases
#   PAPERBOAT_TELEMETRY  off: pbh sends Paperboat no reports of its own errors, from its first command on
#
# Exit codes: 0 done, 1 a step failed (the message says which and what to do), 2 bad option or input,
# 130 interrupted. House style: see cli/tools/install.sh.

set -eu

repository=${PB_REPO:-pinksaucepasta/paperboat}
# The release signing key (an ssh-keygen -Y verify allowed_signers line); the private half is only in CI.
allowed_signers='paperboat-release namespaces="paperboat-release" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAonuBw7PaD+214NxAVb1UwkLzJYWq0VRmpbM2EXsBhg'
docker_docs='install Docker Engine (docs.docker.com/engine/install) and rerun'
# Docker's published signing key fingerprint (docs.docker.com/engine/install/ubuntu).
docker_key_fingerprint=9DC858229FC7DD38854AE2D88D81803C0EBFCD88
lib=/usr/local/lib/paperboat-selfhost
command=/usr/local/bin/pbh
unit=/etc/systemd/system/paperboat-selfhost.service
settings=/etc/paperboat/paperboat.env
state=/var/lib/paperboat-selfhost
images=/var/lib/paperboat-selfhost/images.json # what this host runs; $lib/images.json is what the release offers

say() { printf '%s\n' "$*" >&2; }
fail() { say "pbh installer: $*"; exit 1; }
usage_error() { say "pbh installer: $*"; exit 2; }

check_host() {
  case $repository in */*) ;; *) usage_error "PB_REPO must look like owner/repo." ;; esac
  case /$repository/ in *//*|*/./*|*/../*|*[!A-Za-z0-9_./-]*) usage_error "PB_REPO must look like owner/repo." ;; esac
  case $repository in */*/*) usage_error "PB_REPO must look like owner/repo." ;; esac
  case $(uname -s) in Linux) ;; *) fail "Paperboat self-host currently requires Linux with systemd." ;; esac
  case $(uname -m) in
    x86_64) package_arch=amd64 ;;
    aarch64|arm64) package_arch=arm64 ;;
    *) fail "Unsupported self-host architecture." ;;
  esac
  # A missing download tool is an error that says what to install (Tailscale scripts/installer.sh 399-407).
  command -v curl >/dev/null 2>&1 || fail "curl is missing. Install curl and run the installer again."
  for tool in tar sha256sum install systemctl timeout; do
    command -v "$tool" >/dev/null 2>&1 || fail "Required tool unavailable: $tool"
  done
}

# The install line (PAPERBOAT_JOIN and --api) says where a machine belongs.
check_arguments() {
  api='' control_ca='' previous=''
  for arg in "$@"; do
    [ "$previous" != --api ] || api=$arg
    [ "$previous" != --control-ca ] || control_ca=$arg
    previous=$arg
  done
  # Both or neither, each with its value.
  if [ "$previous" = --api ] || [ "${api:+set}" != "${join:+set}" ]; then
    usage_error "The install command is incomplete; copy it again."
  fi
}

# The line alone: pbh asks what this machine becomes, or goes on with a setup that was not finished. A relay or edge is
# upgraded as before; a Paperboat of one's own, which has the settings file, is left to pbh update.
choose_setup() {
  setup=false unit_there=false
  [ "$#" -eq 0 ] && [ -z "$join" ] || return 0
  ! systemctl cat paperboat-selfhost.service >/dev/null 2>&1 || unit_there=true
  if $elevate test -f "$settings"; then
    if [ "$unit_there" = true ] && { $elevate test -f "$state/server.json" || $elevate test -f "$state/machine.json"; }; then
      say "This machine already runs your Paperboat; nothing was changed. To install the newest version run: pbh update"
      exit 2
    fi
  elif [ "$unit_there" = true ]; then
    return 0
  elif $elevate test -f "$state/selfhost.json"; then
    say "This machine kept the data of a node that was uninstalled. To use it again run a new install command: in the console under Network, your region, Add node, or in the admin panel under Regions, the region, Add node. To start new, delete the folder $state first."
    exit 2
  fi
  setup=true
}

# Stdin is this script, so the questions are answered on the terminal itself. It runs after the installation is complete: a question that
# is left does not take pbh away again.
run_setup() {
  if ! (: < /dev/tty) 2>/dev/null; then
    say "pbh is installed. Run this in a terminal: pbh setup"
    return 0
  fi
  $elevate "$lib/pbh" setup "$@" < /dev/tty
}

# Root helper found like NetBird's installer (release_files/install.sh 25-30): sudo, else doas, unless already root.
find_elevate() {
  elevate=
  [ "$(id -u)" -ne 0 ] || return 0
  # sudo -n first: `sudo -v` would ask a NOPASSWD host for a password running a command never needs.
  if command -v sudo >/dev/null 2>&1; then elevate=sudo; sudo -n true 2>/dev/null || sudo -v
  elif command -v doas >/dev/null 2>&1; then elevate=doas
  else fail "sudo or doas is required to install the system service."; fi
}

# Restores the previous installation when a change started and did not finish; always removes the work directory.
put_back() { # saved mode path: the previous file, or nothing where nothing was
  if [ -f "$work/$1" ]; then $elevate install -m "$2" "$work/$1" "$3.new" && $elevate mv -f "$3.new" "$3"
  else $elevate rm -f "$3"; fi || say "$3 could not be put back; check free disk space and permissions, then run the installer again."
}
cleanup() {
  result=$?
  trap - EXIT HUP INT TERM
  rm -f "$work/package.tar.gz" "$work/pbh" "$work/images.json" # room for the previous files
  if [ "$mutation_started" = true ] && [ "$installation_complete" = false ]; then
    say "Installation failed; restoring previous executable, image configuration and service."
    if [ -f "$work/previous-images" ]; then put_back previous-images 0600 "$images"; fi
    put_back previous-pbh 0755 "$lib/pbh"
    put_back previous-list 0644 "$lib/images.json"
    put_back previous-command 0755 "$command"
    [ -f "$work/previous-unit" ] || $elevate systemctl disable --now paperboat-selfhost.service >/dev/null 2>&1 || true
    put_back previous-unit 0644 "$unit"
    $elevate systemctl daemon-reload || true
    if [ "$previous_active" = true ]; then
      $elevate systemctl restart paperboat-selfhost.service || say "Previous files restored. Run: sudo systemctl restart paperboat-selfhost.service"
    else
      $elevate timeout 30 systemctl stop paperboat-selfhost.service >/dev/null 2>&1 || true
    fi
  fi
  [ "$staged" = false ] || $elevate rm -f "$lib/pbh.new" "$lib/images.json.new" "$command.new" "$unit.new" "$images.new" || true
  rm -rf "$work"
  exit "$result"
}

fetch() { # url max_seconds max_bytes output
  curl --fail --silent --show-error --location --proto '=https' --tlsv1.2 --proto-redir '=https' --connect-timeout 15 \
    --max-time "$2" --max-filesize "$3" "$1" -o "$4"
}

# The newest version is the one GitHub marks Latest, as for pb: only a release that went through every stage is. The newest
# `selfhost-<version>` tag may still be a release that only our own servers try.
resolve_version() {
  version=${PB_VERSION:-}
  if [ -z "$version" ]; then
    latest=$(curl --fail --silent --show-error --location --head --proto '=https' --tlsv1.2 --proto-redir '=https' --connect-timeout 15 \
      --max-time 60 -o /dev/null -w '%{url_effective}' "https://github.com/$repository/releases/latest") ||
      fail "Could not reach GitHub to find the latest release; check your network and rerun."
    case $latest in */releases/tag/*) version=${latest##*/} ;; *) fail "$repository has no published release yet." ;; esac
  fi
  case $version in 20[0-9][0-9].[0-9][0-9].[0-9][0-9].*) ;; *) fail "$version is not a release version like 2026.11.18.1." ;; esac
  case ${version#????.??.??.} in 0) ;; ''|0*|*[!0123456789]*) fail "$version is not a release version like 2026.11.18.1." ;; esac
  tag=selfhost-$version
  release_url="https://github.com/$repository/releases/download/$tag"
}

# A missing ssh-keygen is installed with the system package manager, as NetBird and Tailscale install gnupg
# (NetBird add_apt_repo, Tailscale scripts/installer.sh 545-548); verification is never skipped.
install_ssh_keygen() {
  say "Installing OpenSSH to check the release"
  if command -v apt-get >/dev/null 2>&1; then
    $elevate apt-get update -qq && $elevate env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq openssh-client
  elif command -v dnf >/dev/null 2>&1; then $elevate dnf install -y openssh
  elif command -v yum >/dev/null 2>&1; then $elevate yum install -y openssh
  elif command -v apk >/dev/null 2>&1; then $elevate apk add --no-cache openssh-keygen
  elif command -v pacman >/dev/null 2>&1; then $elevate pacman -S --noconfirm openssh
  elif command -v zypper >/dev/null 2>&1; then $elevate zypper --non-interactive install openssh
  else return 1; fi
}

# SHA256SUMS is trusted only when its signature verifies and its first line names this release, so a signed
# file from another release cannot be replayed here. The package is accepted only with its exact members.
download_and_verify() {
  fetch "$release_url/SHA256SUMS" 60 1048576 "$work/SHA256SUMS" ||
    fail "Could not download SHA256SUMS for $tag; check the version and your network."
  fetch "$release_url/SHA256SUMS.sig" 60 65536 "$work/SHA256SUMS.sig" || fail "Could not download SHA256SUMS.sig for $tag; check your network and run the installer again."
  if ! command -v ssh-keygen >/dev/null 2>&1; then
    install_ssh_keygen ||
      fail "ssh-keygen is required to verify the release signature and could not be installed here; install OpenSSH (openssh-client) and rerun."
    command -v ssh-keygen >/dev/null 2>&1 || fail "ssh-keygen is still missing after installing OpenSSH."
  fi
  printf '%s\n' "$allowed_signers" > "$work/allowed_signers"
  ssh-keygen -Y verify -f "$work/allowed_signers" -I paperboat-release -n paperboat-release \
    -s "$work/SHA256SUMS.sig" < "$work/SHA256SUMS" > /dev/null 2>&1 ||
    fail "The release signature on SHA256SUMS is not valid (needs ssh-keygen from OpenSSH 8.0 or newer); nothing was installed."
  [ "$(sed -n 1p "$work/SHA256SUMS")" = "# paperboat-release $tag" ] || fail "SHA256SUMS is signed for a different release than $tag."
  package=paperboat-selfhost-linux-$package_arch.tar.gz
  package_sha256=$(awk -v a="$package" '$2 == a { print $1; n++ } END { if (n != 1) exit 1 }' "$work/SHA256SUMS") ||
    fail "SHA256SUMS does not list $package exactly once."
  [ ${#package_sha256} -eq 64 ] || fail "Invalid release digest."
  case $package_sha256 in *[!0-9a-f]*) fail "Invalid release digest." ;; esac
  fetch "$release_url/$package" 120 134217728 "$work/package.tar.gz" || fail "Could not download $package; check your network and rerun."
  printf '%s  %s\n' "$package_sha256" "$work/package.tar.gz" | sha256sum --check --status ||
    fail "Release integrity check failed; installation unchanged."
  tar -tzf "$work/package.tar.gz" > "$work/members"
  while IFS= read -r member; do
    case $member in pbh|LICENSE|tailscale.LICENSE|manifest.json|images.json) ;; *) fail "Invalid package member; installation unchanged." ;; esac
  done < "$work/members"
  tar -xzf "$work/package.tar.gz" --no-same-owner --no-same-permissions -C "$work"
  rm -f "$work/package.tar.gz"
  for member in pbh images.json; do
    if [ ! -f "$work/$member" ] || [ -L "$work/$member" ]; then fail "Incomplete release package; installation unchanged."; fi
  done
}

# Docker Engine, the documented production way (docs.docker.com/engine/install): Docker's own apt repository,
# pinned to its signing key's published fingerprint. No downloaded script is run. An installed Docker 20.10 or
# newer is left alone, and no Docker daemon configuration is changed either way.
ensure_docker() {
  if command -v docker >/dev/null 2>&1; then
    docker_version=$(docker --version 2>/dev/null | sed -n 's/^Docker version \([0-9][0-9]*\)\.\([0-9][0-9]*\).*/\1 \2/p')
    major=${docker_version%% *} minor=${docker_version#* }
    case $major$minor in ''|*[!0-9]*) fail "Could not read the installed Docker version; $docker_docs." ;; esac
    if [ "$major" -lt 20 ] || { [ "$major" -eq 20 ] && [ "$minor" -lt 10 ]; }; then
      fail "Docker $major.$minor is older than 20.10; upgrade Docker Engine (docs.docker.com/engine/install) and rerun."
    fi
  else
    install_docker
  fi
  $elevate docker info >/dev/null || fail "Docker is not running. Run sudo systemctl start docker, then run the installer again."
}

# shellcheck disable=SC1091 # /etc/os-release is read on the target host
install_docker() {
  command -v apt-get >/dev/null 2>&1 || fail "Docker is required and could not be installed here; $docker_docs."
  docker_os=$(. /etc/os-release && echo "${ID:-}")
  docker_codename=$(. /etc/os-release && echo "${UBUNTU_CODENAME:-${VERSION_CODENAME:-}}")
  case $docker_os in
    ubuntu|debian) ;;
    *) [ -n "$(. /etc/os-release && echo "${UBUNTU_CODENAME:-}")" ] || fail "Docker's repository does not cover $docker_os; $docker_docs."
       docker_os=ubuntu ;;
  esac
  case $docker_codename in ''|*[!a-z]*) fail "Could not read this system's release name; $docker_docs." ;; esac
  echo "Installing Docker"
  $elevate apt-get update -qq && $elevate env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq ca-certificates curl gnupg
  curl --fail --silent --show-error --location --proto '=https' --tlsv1.2 --proto-redir '=https' --connect-timeout 10 \
    --max-time 60 --max-filesize 1048576 "https://download.docker.com/linux/$docker_os/gpg" -o "$work/docker.asc"
  # Exactly one primary key, and it is the one Docker publishes.
  fingerprints=$(gpg --show-keys --with-colons "$work/docker.asc" |
    awk -F: '$1 == "pub" { want = 1; next } $1 == "fpr" && want { print $10; want = 0 }')
  [ "$fingerprints" = "$docker_key_fingerprint" ] ||
    fail "Docker's signing key does not match its published fingerprint; nothing was installed."
  $elevate install -m 0755 -d /etc/apt/keyrings
  $elevate install -m 0644 "$work/docker.asc" /etc/apt/keyrings/docker.asc
  printf 'deb [arch=%s signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/%s %s stable\n' \
    "$(dpkg --print-architecture)" "$docker_os" "$docker_codename" > "$work/docker.list"
  $elevate install -m 0644 "$work/docker.list" /etc/apt/sources.list.d/docker.list
  $elevate apt-get update -qq && $elevate env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq docker-ce docker-ce-cli containerd.io
}

# Keeps the previous files for cleanup and writes the new ones beside them. Only then the service stops, pbh is replaced
# atomically and installs: a full disk ends the installer while everything still runs.
install_pbh() {
  if [ -f "$lib/pbh" ]; then cp "$lib/pbh" "$work/previous-pbh"; fi
  if [ -f "$lib/images.json" ]; then cp "$lib/images.json" "$work/previous-list"; fi
  if [ -f "$command" ]; then cp "$command" "$work/previous-command"; fi
  if $elevate test -f "$images"; then $elevate cp "$images" "$work/previous-images"; fi
  if [ -f "$unit" ]; then cp "$unit" "$work/previous-unit"; fi
  $elevate install -d -m 0755 "$lib"
  staged=true
  { $elevate install -m 0755 "$work/pbh" "$lib/pbh.new" && $elevate install -m 0644 "$work/images.json" "$lib/images.json.new" &&
    $elevate install -m 0755 "$work/pbh" "$command.new"; } || fail "Could not write pbh; check free disk space and permissions, then run the installer again. Nothing was changed."
  mutation_started=true
  if systemctl is-active --quiet paperboat-selfhost.service; then
    previous_active=true
    $elevate timeout 30 systemctl stop paperboat-selfhost.service
  fi
  $elevate mv -f "$lib/pbh.new" "$lib/pbh"
  $elevate mv -f "$lib/images.json.new" "$lib/images.json"
  $elevate mv -f "$command.new" "$command"
  [ "$setup" = true ] || $elevate "$lib/pbh" install "$@"
  installation_complete=true
}

main() {
  join=${PAPERBOAT_JOIN:-}
  unset PAPERBOAT_JOIN
  check_host
  check_arguments "$@"
  find_elevate
  choose_setup "$@"
  work=$(mktemp -d)
  previous_active=false staged=false mutation_started=false installation_complete=false
  trap cleanup EXIT
  trap 'exit 130' HUP INT TERM
  # The join token goes to pbh in a file only this user can read: sudo writes the commands it runs to a log.
  if [ -n "$join" ]; then
    (umask 077 && printf '%s\n' "$join" > "$work/join")
    set -- "$@" --join-file "$work/join"
  fi
  # pbh takes nothing from this shell, so it gets the web proxy the same way.
  proxy=${https_proxy:-${HTTPS_PROXY:-${http_proxy:-${HTTP_PROXY:-}}}} proxy_file=''
  if [ -n "$proxy" ]; then
    (umask 077 && printf '%s\n' "$proxy" > "$work/proxy")
    proxy_file=$work/proxy
    set -- "$@" --proxy-file "$proxy_file"
  fi
  no_telemetry=''
  case ${PAPERBOAT_TELEMETRY:-on} in on|1|true) ;; *) no_telemetry=--no-telemetry; set -- "$@" "$no_telemetry" ;; esac
  resolve_version
  download_and_verify
  # pbh owns the supported-host policy and asks whether the install line can still be used; refuse before privileged changes.
  # With a line it runs as root: a machine that is a node already asks with its own credential, which only root reads.
  if [ -n "$join" ]; then $elevate "$work/pbh" check-host --api "$api" --join-file "$work/join" ${control_ca:+--control-ca "$control_ca"} ${proxy_file:+--proxy-file "$proxy_file"} $no_telemetry; else "$work/pbh" check-host $no_telemetry; fi
  ensure_docker
  install_pbh "$@"
  [ "$setup" = false ] || run_setup "$@"
}

main "$@"
