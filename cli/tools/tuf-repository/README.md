# TUF repository publisher

The initial public root is signed offline on macos-test and committed at
`shared/tufroot/trusted-root.json`. Its private root key stays
on macos-test. Publication jobs never create or load an offline private key.

Set `PAPERBOAT_TUF_ONLINE_KEY` through the job secret environment: unpadded standard
base64 of the 32-byte Ed25519 seed. The root must authorize this same key, at
threshold one, for targets, snapshot and timestamp. CI jobs also set
`PAPERBOAT_TUF_CI=1`; workstation signing runs on macOS.

Initialize an absent repository directory using the approved public root:

```sh
go run ./tools/tuf-repository init -repository /absolute/repository \
  -trusted-root /absolute/paperboat/shared/tufroot/trusted-root.json
```

Use the existing `publish`, `refresh`, `refresh-targets`, `promote`, `pause`, `quarantine`, `status`,
`validate-signers` and `verify-published` commands against that repository.
`validate-signers -repository DIR -trusted-root FILE` checks the complete numbered
root chain and the online key without changing repository metadata. No local
signing-state file, Keychain item or separate metadata repository is required.

Kept versions: `add-selfhost -channel stable` also signs `versions/<version>.json`, one small file (`release.json` of the
`selfhost-<version>` release, written by `version-file`) that names every asset of that release with its sha256: pb for every
platform, the two pbh packages and the Paperboat app. An entry is never changed or removed, so any stable version can be installed
again. `publish-tuf-origin.sh` refuses a list that drops one; signing warns when the list reaches 80 % of what clients read.

Release channels: `publish` and `add-selfhost` take `-channel stable|next` (default stable). next signs a release as
`next/<asset>` and `next/selfhost/…` targets in the same targets role, signed by the same online key, as soon as it is
released; stable signs today's names only after the fleet is deployed and drops the next targets it caught up with. A next
target is always newer than stable (`verify-published` refuses anything else). pb, `pb update` and `pbh update` follow
next only when the machine's route is next (`PAPERBOAT_ROUTE=next`, `shared/releaseindex.Channel`); the server and every
other machine read stable only.

`refresh-targets` renews the 90-day targets expiry (and snapshot and timestamp) without changing a target; `refresh`
cannot do that. Expiry alerts and root rotation: `server/docs/runbooks/release-metadata.md`.
