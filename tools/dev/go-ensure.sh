#!/usr/bin/env bash
# The one Go every test and build path uses: the version in the repo's .go-version (GO_VERSION overrides it for a checkout without one).
#   gobin=$(tools/dev/go-ensure.sh) || exit; export PATH=$gobin:$PATH GOTOOLCHAIN=local    prints the bin directory of exactly that Go
#   tools/dev/go-ensure.sh --check                                                          fails unless the `go` on PATH is exactly that Go
# The Go already on PATH is used when it is exactly that version (CI's actions/setup-go); otherwise a copy cached per host in
# ~/.local/go<version> (downloaded once and checked against Google's published sha256; hosted images ship older Go). A host whose Go
# differs, or a download that fails, is an error that names both versions: never a silent fallback to another Go.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
want=${GO_VERSION:-$(tr -d ' \t\r\n' < "$here/../../.go-version")}
[[ $want =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "go-ensure: '$want' is not a Go release like 1.27.5" >&2; exit 2; }

# have BIN_DIR: the Go version that bin directory (or PATH, empty) really runs, with no toolchain switching.
have() { GOTOOLCHAIN=local PATH="${1:+$1:}$PATH" go env GOVERSION 2>/dev/null || echo none; }

if [ "${1:-}" = --check ]; then
  got=$(have '')
  [ "$got" = "go$want" ] || { echo "go-ensure: this host's go is $got ($(command -v go || echo 'not on PATH')); the repo requires go$want. Run through tools/dev/go-ensure.sh or install it." >&2; exit 1; }
  exit 0
fi

path_go=$(command -v go || true)
if [ -n "$path_go" ] && [ "$(have '')" = "go$want" ]; then dirname "$path_go"; exit 0; fi

dir=$HOME/.local/go$want
if [ ! -x "$dir/bin/go" ] && [ ! -x "$dir/bin/go.exe" ]; then
  case "$(uname -s)-$(uname -m)" in
    Linux-x86_64) target=linux-amd64.tar.gz ;; Linux-aarch64 | Linux-arm64) target=linux-arm64.tar.gz ;;
    Darwin-arm64) target=darwin-arm64.tar.gz ;; Darwin-x86_64) target=darwin-amd64.tar.gz ;;
    MINGW*-x86_64 | MSYS*-x86_64 | CYGWIN*-x86_64) target=windows-amd64.zip ;;
    *) echo "go-ensure: no Go download for $(uname -s)-$(uname -m); install go$want by hand" >&2; exit 1 ;;
  esac
  name=go$want.$target url=https://dl.google.com/go/go$want.$target
  tmp=$(mktemp -d "$HOME/.local/go-ensure.XXXXXX" 2>/dev/null || { mkdir -p "$HOME/.local" && mktemp -d "$HOME/.local/go-ensure.XXXXXX"; })
  trap 'rm -rf "$tmp"' EXIT
  echo "go-ensure: no go$want on this host (its go is $(have '')); downloading $name" >&2
  curl -fsSL --retry 3 --max-time 600 -o "$tmp/$name" "$url" || { echo "go-ensure: download of $url failed; check the host's network" >&2; exit 1; }
  sum=$(curl -fsSL --retry 3 --max-time 60 "$url.sha256" | tr -d ' \t\r\n') || { echo "go-ensure: cannot fetch $url.sha256" >&2; exit 1; }
  [[ $sum =~ ^[0-9a-f]{64}$ ]] || { echo "go-ensure: $url.sha256 is not a sha256" >&2; exit 1; }
  got=$( (sha256sum "$tmp/$name" 2>/dev/null || shasum -a 256 "$tmp/$name") | cut -d' ' -f1)
  [ "$got" = "$sum" ] || { echo "go-ensure: $name sha256 is $got, expected $sum" >&2; exit 1; }
  case $target in
    *.zip) python3 -I -c 'import sys, zipfile; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])' "$tmp/$name" "$tmp/x" ;;
    *) mkdir "$tmp/x" && tar -xzf "$tmp/$name" -C "$tmp/x" ;;
  esac
  mv "$tmp/x/go" "$dir" 2>/dev/null || [ -d "$dir/bin" ] # a parallel run may have installed it first
fi
got=$(have "$dir/bin")
[ "$got" = "go$want" ] || { echo "go-ensure: $dir has $got, the repo requires go$want; delete $dir and run again" >&2; exit 1; }
echo "$dir/bin"
