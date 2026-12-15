#!/bin/sh
# Build only the requested Linux artifact in an explicit ignored output directory.
set -eu
if [ "$#" -ne 3 ]; then echo 'Usage: package-selfhost.sh VERSION amd64|arm64 ABSOLUTE_OUTPUT_DIR' >&2; exit 2; fi
version=$1
arch=$2
output=$3
address_url=${PAPERBOAT_SELFHOST_ADDRESS_URL:?set the configured HTTPS selfhost address endpoint}
relay_image=${PAPERBOAT_SELFHOST_RELAY_IMAGE:?set the configured relay image}
edge_image=${PAPERBOAT_SELFHOST_EDGE_IMAGE:?set the configured edge image}
# pbh install --server: the server and Caddy images, and the signed release feed it updates from.
server_image=${PAPERBOAT_SELFHOST_SERVER_IMAGE:?set the configured server image}
proxy_image=${PAPERBOAT_SELFHOST_PROXY_IMAGE:?set the pinned Caddy image}
release_url=${PAPERBOAT_SELFHOST_RELEASE_URL:?set the signed release feed https://HOST/tuf}
for image in "$relay_image" "$edge_image" "$server_image" "$proxy_image"; do case "$image" in *[!A-Za-z0-9:/._@-]*|'') echo 'Invalid container image reference.' >&2; exit 2;; esac; done
case "$address_url" in https://*) ;; *) echo 'Address endpoint must use HTTPS.' >&2; exit 2;; esac
case "$address_url" in *[!A-Za-z0-9:/._-]*) echo 'Address endpoint contains unsupported characters.' >&2; exit 2;; esac
case "$release_url" in https://*/tuf) ;; *) echo 'Release feed must be https://HOST/tuf.' >&2; exit 2;; esac
case "$release_url" in *[!A-Za-z0-9:/._-]*) echo 'Release feed contains unsupported characters.' >&2; exit 2;; esac
case "$arch" in amd64|arm64) ;; *) echo 'Architecture must be amd64 or arm64.' >&2; exit 2;; esac
case "$output" in /*/.build/*) ;; *) echo 'Output must be an absolute path beneath an ignored .build directory.' >&2; exit 2;; esac
case "$version" in *[!A-Za-z0-9._-]*|'') echo 'Invalid version.' >&2; exit 2;; esac
repo=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
# pbh is released only from a clean checkout of a commit on origin/main (deploy/main_commit.py); `pbh version` names it.
commit=$(git -C "$repo" rev-parse --verify HEAD)
python3 "$repo/deploy/main_commit.py" check "$commit" >/dev/null
changes=$(git -C "$repo" status --porcelain)
if [ -n "$changes" ]; then echo "refused: the checkout has uncommitted changes, so pbh would not be built from $commit" >&2; exit 1; fi
mkdir -p "$output"
package_tmp=$(mktemp -d "$output/.package.XXXXXX")
trap 'rm -rf "$package_tmp"' EXIT HUP INT TERM
(cd "$repo/helper" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags "-s -w -X main.version=$version -X main.commit=$commit -X main.defaultAddressURL=$address_url -X main.defaultRelayImage=$relay_image -X main.defaultEdgeImage=$edge_image -X main.defaultServerImage=$server_image -X main.defaultProxyImage=$proxy_image -X main.defaultReleaseURL=$release_url" -o "$package_tmp/pbh" ./cmd/pbh)
cp "$repo/LICENSE" "$package_tmp/LICENSE"
(cd "$repo/relay" && cp "$(go list -m -f '{{.Dir}}' tailscale.com)/LICENSE" "$package_tmp/tailscale.LICENSE")
printf '{"version":"%s","os":"linux","arch":"%s"}\n' "$version" "$arch" > "$package_tmp/manifest.json"
# Reproducible bytes: the release's stable publish rebuilds the package its next publish already released, and
# release.yml accepts an existing selfhost-<version> release only when every byte is identical. Fixed modes, owner,
# file order and mtime (the commit's), and no gzip name or timestamp.
chmod 0755 "$package_tmp/pbh"
chmod 0644 "$package_tmp/LICENSE" "$package_tmp/tailscale.LICENSE" "$package_tmp/manifest.json"
tar --format=gnu --owner=0 --group=0 --numeric-owner --mtime="@$(git -C "$repo" log -1 --format=%ct "$commit")" \
  -cf "$package_tmp/package.tar" -C "$package_tmp" pbh LICENSE tailscale.LICENSE manifest.json
gzip -9 -n -c "$package_tmp/package.tar" > "$output/paperboat-selfhost-linux-$arch.tar.gz"
(cd "$output" && sha256sum paperboat-selfhost-linux-*.tar.gz > SHA256SUMS)
printf '%s\n' "$output/paperboat-selfhost-linux-$arch.tar.gz"
