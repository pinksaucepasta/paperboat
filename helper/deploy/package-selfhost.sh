#!/bin/sh
# Build only the requested Linux artifact in an explicit ignored output directory.
set -eu
if [ "$#" -ne 3 ]; then echo 'Usage: package-selfhost.sh VERSION amd64|arm64 ABSOLUTE_OUTPUT_DIR' >&2; exit 2; fi
version=$1
arch=$2
output=$3
address_url=${PAPERBOAT_SELFHOST_ADDRESS_URL:?set the configured HTTPS selfhost address endpoint}
docs_url=${PAPERBOAT_SELFHOST_DOCS_URL:?set the HTTPS address of the documentation}
# The containers pbh runs, one "part image" line each. images.json in the signed package names them, so the signature covers
# their content: every image must carry its sha256 digest.
images=${PAPERBOAT_SELFHOST_IMAGES:?set the image list, one "part name:tag@sha256:<digest>" line each}
release_url=${PAPERBOAT_SELFHOST_RELEASE_URL:?set the signed release feed https://HOST/tuf}
case "$version" in *[!A-Za-z0-9._-]*|'') echo 'Invalid version.' >&2; exit 2;; esac
images_json=$(printf '%s\n' "$images" | awk -v version="$version" '
  !NF { next }
  NF != 2 || $1 !~ /^[a-z][a-z-]*$/ || seen[$1]++ || $2 !~ /^[A-Za-z0-9][A-Za-z0-9._:\/-]*@sha256:[0-9a-f]+$/ || length($2) - index($2, "@") != 71 { print "Not an image with its sha256 digest: " $0 > "/dev/stderr"; bad = 1; exit }
  { list = list (list == "" ? "" : ",") "\"" $1 "\":\"" $2 "\"" }
  END { if (bad) exit 2; printf "{\"version\":\"%s\",\"images\":{%s}}\n", version, list }') || exit 2
for part in server server-ee console admin edge relay caddy; do
  case "$images_json" in *"\"$part\":"*) ;; *) echo "The image list has no $part." >&2; exit 2;; esac
done
case "$address_url" in https://*) ;; *) echo 'Address endpoint must use HTTPS.' >&2; exit 2;; esac
case "$address_url" in *[!A-Za-z0-9:/._-]*) echo 'Address endpoint contains unsupported characters.' >&2; exit 2;; esac
case "$docs_url" in *[!A-Za-z0-9:/._-]*|"") echo 'Documentation address contains unsupported characters.' >&2; exit 2;; https://*) ;; *) echo 'Documentation address must use HTTPS.' >&2; exit 2;; esac
case "$release_url" in https://*/tuf) ;; *) echo 'Release feed must be https://HOST/tuf.' >&2; exit 2;; esac
case "$release_url" in *[!A-Za-z0-9:/._-]*) echo 'Release feed contains unsupported characters.' >&2; exit 2;; esac
# Where pbh reports its own errors. Only a release has it; empty is no reports.
sentry_dsn=${SENTRY_DSN:-}
case "$sentry_dsn" in *[!A-Za-z0-9:/@.-]*) echo 'SENTRY_DSN contains unsupported characters.' >&2; exit 2;; esac
[ -z "$sentry_dsn" ] || printf '%s\n' "$sentry_dsn" | LC_ALL=C grep -Eq '^https://[A-Za-z0-9]+@[A-Za-z0-9.-]+(:[0-9]+)?/[0-9]+$' || {
  echo 'SENTRY_DSN must be an HTTPS DSN.' >&2; exit 2; }
reporting=github.com/pinksaucepasta/paperboat/shared/reporting
case "$arch" in amd64|arm64) ;; *) echo 'Architecture must be amd64 or arm64.' >&2; exit 2;; esac
case "$output" in /*/.build/*) ;; *) echo 'Output must be an absolute path beneath an ignored .build directory.' >&2; exit 2;; esac
repo=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
# pbh is released only from a clean checkout of a commit on origin/main (tools/release/main_commit.py); `pbh version` names it.
commit=$(git -C "$repo" rev-parse --verify HEAD)
python3 "$repo/tools/release/main_commit.py" check "$commit" >/dev/null
changes=$(git -C "$repo" status --porcelain)
if [ -n "$changes" ]; then echo "refused: the checkout has uncommitted changes, so pbh would not be built from $commit" >&2; exit 1; fi
mkdir -p "$output"
package_tmp=$(mktemp -d "$output/.package.XXXXXX")
trap 'rm -rf "$package_tmp"' EXIT HUP INT TERM
(cd "$repo/helper" && go run github.com/pinksaucepasta/paperboat/shared/notices/gen -goos linux -goarch "$arch" -o ../shared/notices/notices.txt.gz ./cmd/pbh)
(cd "$repo/helper" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -tags notices -ldflags "-s -w -X github.com/pinksaucepasta/paperboat/shared/buildinfo.Version=$version -X github.com/pinksaucepasta/paperboat/shared/buildinfo.Commit=$commit -X main.defaultAddressURL=$address_url -X main.defaultReleaseURL=$release_url -X main.defaultDocsURL=$docs_url -X $reporting.DefaultDSN=$sentry_dsn -X $reporting.DefaultRelease=paperboat-selfhost:$version" -o "$package_tmp/pbh" ./cmd/pbh)
cp "$repo/LICENSE" "$package_tmp/LICENSE"
(cd "$repo/relay" && cp "$(go list -m -f '{{.Dir}}' tailscale.com)/LICENSE" "$package_tmp/tailscale.LICENSE")
printf '{"version":"%s","os":"linux","arch":"%s"}\n' "$version" "$arch" > "$package_tmp/manifest.json"
printf '%s\n' "$images_json" > "$package_tmp/images.json"
# Reproducible bytes: the release's stable publish rebuilds the package its next publish already released, and
# release.yml accepts an existing selfhost-<version> release only when every byte is identical. Fixed modes, owner,
# file order and mtime (the commit's), and no gzip name or timestamp.
chmod 0755 "$package_tmp/pbh"
chmod 0644 "$package_tmp/LICENSE" "$package_tmp/tailscale.LICENSE" "$package_tmp/manifest.json" "$package_tmp/images.json"
tar --format=gnu --owner=0 --group=0 --numeric-owner --mtime="@$(git -C "$repo" log -1 --format=%ct "$commit")" \
  -cf "$package_tmp/package.tar" -C "$package_tmp" pbh LICENSE tailscale.LICENSE manifest.json images.json
gzip -9 -n -c "$package_tmp/package.tar" > "$output/paperboat-selfhost-linux-$arch.tar.gz"
(cd "$output" && sha256sum paperboat-selfhost-linux-*.tar.gz > SHA256SUMS)
printf '%s\n' "$output/paperboat-selfhost-linux-$arch.tar.gz"
