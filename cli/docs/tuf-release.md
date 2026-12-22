# TUF release operations

Paperboat publishes five canonical native product assets. The signer accepts any nonempty subset of them; the release workflow publishes all five. Each is the complete unified `pb` executable for its platform and architecture:

- `pb-linux-amd64`
- `pb-linux-arm64`
- `pb-darwin-arm64`
- `pb-windows-amd64.exe`
- `pb-windows-arm64.exe`

Linux assets are raw ELF executables. The macOS asset is a raw arm64 Mach-O executable, ad-hoc signed by the release runner. The Windows assets are PE executables and are **not Authenticode-signed**: trust comes from the signed TUF metadata (updates) and the signed `SHA256SUMS` (first install), exactly as on Linux, and no client checks a publisher certificate. Windows SmartScreen may warn if someone downloads `pb.exe` by hand in a browser (the browser adds a Mark-of-the-Web); the PowerShell one-liner below downloads with `Invoke-WebRequest`, which adds none. **Enabling signing later** needs no client change: the signed release index carries `authenticode_signed` on a Windows target, and clients (updater, installer, `nativesignature.VerifyRelease`) require a valid Authenticode signature whose signer certificate simple name equals `buildinfo.WindowsPublisher` only for targets so marked. To turn it on, sign the Windows binaries in the Windows jobs, build with `-X .../buildinfo.WindowsPublisher=<certificate name>`, pass `-windows-authenticode-signed` to the signer, and teach the fixed `install.ps1` to check the signature before it runs the download. The release workflow marks nothing today. Re-verification of an already installed baseline (recovery, previous-binary checks) does not carry the mark. Each Windows product is built and smoke-tested with `--version` on a native runner (`windows-2025`, `windows-11-arm`), which records the native-qualification evidence the signer requires. The executable's public `install` command installs the machine's one system copy, with its command at `/usr/local/bin/pb` (Windows: `C:\Program Files\Paperboat`). The installed executable handles CLI commands and explicit `pb daemon` service invocations.

Darwin verification requires a valid executable code signature (`codesign --verify --deep --strict`). Gatekeeper admission is not an updater authenticity gate; the updater retains TUF verification and executable format validation without requiring a Gatekeeper override.

## Distribution contract

GitHub Releases hosts the five canonical products, and with them the first-install verifier: `SHA256SUMS` (one
`sha256sum` line per product, headed by `# paperboat-release <version>`) and `SHA256SUMS.sig`, an `ssh-keygen -Y sign
-n paperboat-release` signature made in CI with a dedicated ed25519 key that exists only in the protected `paperboat-tuf-published` GitHub environment
(`PAPERBOAT_RELEASE_SIGNING_KEY`). The server's release origin serves only:

- signed TUF metadata under `/tuf/metadata/`

The origin's `tuf/targets/` directory must be empty. No release binary bytes are copied to the origin, and **the origin
serves no install script**: first install does not depend on a Paperboat server.

Each TUF target is one of the five canonical asset names. Its custom metadata has schema `paperboat.tuf-asset/v1`, kind `github-release-asset`, and includes:

- `version`, `platform`, `architecture`, and `format`
- `asset_name`, `repository`, immutable GitHub `url`
- `sha256` and `length`
- the signed `release_index` policy

For first installation, the fixed installers (`cli/tools/install.sh`, `cli/tools/install.ps1`, the same bytes for every release) resolve
the latest release (`github.com/<owner>/<repo>/releases/latest`, set only after the release is fully published, or
`PB_VERSION`), download the product, `SHA256SUMS` and `SHA256SUMS.sig` from that one release, verify the signature
with the public key embedded in the script, require the first line of `SHA256SUMS` to name that release (a signed file of another release cannot be replayed), and check the product's
SHA-256 against it before running anything. A missing `ssh-keygen` is installed with the system package manager (or the Windows OpenSSH
client); verification is never skipped. `pb install` validates the administrator-approved baseline bytes, format, and hash. This first download has no local TUF-signature verification. After installation, clients use the full TUF trust root and signed metadata to select release targets, check artifact length and SHA-256, activate updates, and enforce rollback protection.

On Unix, `pb update status` reports a recorded activation failure after recovery.
If the transaction or activation record cannot be read, it returns
`recovery_required` instead of reporting activation complete; completion remains
unknown until the updater can read its recovery state. The transaction preserves signed artifact identity and activation/recovery deadlines across helper restarts. The native installer transaction owns executable cutover. Completed Unix bootstrap binds the enrolled user daemon to the canonical installed executable; activation and rollback verify the running daemon and updater versions.

If an older activation helper cannot recover, a verified newer native reinstall can supersede its transaction. The updater verifies the installed executable against the signed payload and requires a strictly newer version before recording the new installation as idle and retiring the obsolete handoff. Recovery does not require editing the journal or replacing the helper by hand, and reinstall does not waive TUF verification or rollback protection.

The embedded release key and GitHub (repository and release write access) are the first-install trust anchor, together with the redirect that serves the script at the public install address. A compromise of either could change what new installs run; first installation has no local TUF-signature verification. Once installed, full TUF verification protects future updates and rollback against compromise of GitHub asset or metadata hosting. The release key is separate from the TUF keys; rotating it means releasing new installers that embed the new public key.

## Release sequence

1. Create and push a release tag.
2. The workflow validates the tag and source commit, the protected release endpoints and that the production metadata origin is readable, and that the deployed server already contains this release's server and shared commits (server first, then client).
3. It builds the five assets (Linux amd64 and arm64, macOS arm64, Windows amd64 and arm64) and smoke-tests each with `--version`; the Windows jobs also record native-qualification evidence.
4. It signs `SHA256SUMS` (`cli/tools/sign-release-assets.sh`, which also proves the public key embedded in `install.sh` and `install.ps1` verifies it), creates or resumes the GitHub release through the GitHub API, uploads the missing assets as a draft (the five products, `SHA256SUMS`, `SHA256SUMS.sig`, `install.sh`, `install.ps1` and the self-host `selfhost-install.sh`), and verifies the API-reported size and digest.
5. The TUF signer updates the signed targets with their GitHub URLs and inline release policy.
6. The workflow stages the TUF metadata for atomic activation on the server origin, verifies the public `SHA256SUMS` and its signature against each installer's key, and only then marks the release Latest.

The release workflow runs no test suite of its own: every push to `main` runs the CircleCI pipeline and `test.yml` (every module, macOS and Windows, the server checks), and the release builds are smoke-tested with `--version` before publication. No separate binary transfer or checksum-file handoff is part of the release.

## Installers

Users start with the fixed installer, which `get.<domain>` redirects to the Latest release's asset, `https://github.com/<owner>/<repo>/releases/latest/download/install.sh` (`get.<domain>/selfhost` to `selfhost-install.sh`; a Cloudflare redirect rule keyed on the `PowerShell` user agent for `install.ps1`, everything else gets `install.sh`), so the one-liner runs the installer of the release it installs:

`curl -fsSL https://get.pprbt.dev | sh`

Windows (PowerShell):

`irm https://get.pprbt.dev | iex`

Environment variables (all optional): `PB_TOKEN` (a dashboard enrollment token), `PB_NAME` (machine name), `PB_RECIPE` (pair from a recipe token), `PB_VERSION` (a release instead of the latest), `PB_REPO` (`owner/repo` of the releases). The self-host installer is `https://get.pprbt.dev/selfhost`; it reads the signed `selfhost-<version>` GitHub releases the same way.

The PowerShell installer selects `pb-windows-amd64.exe` or `pb-windows-arm64.exe`, downloads it with `Invoke-WebRequest`, checks the signed `SHA256SUMS`, runs `pb install --json` (which asks for administrator approval), then `pb pair` with a dashboard token or `pb login` for browser approval.

Before first execution, the shell installer verifies the release signature and the product's SHA-256. On Linux and macOS the installer invokes the checked executable as `pb install --json`, which escalates its privileged steps with `sudo` or `doas`. `pb install` validates the administrator-approved baseline bytes, format, and hash, installs the one system copy, whose service runs as the operator (the account that installed), and returns the command path in `data.executable` (`/usr/local/bin/pb`). First installation does not locally authenticate a TUF signature. Ordinary installation preserves enrollment and settings. A dashboard/token pairing securely stages the required token, then asks the installed binary to classify the protected resume journal. The same token resumes the existing partial pairing without reset or a replacement install. A new token runs confirmed `pb reset`, which synchronously removes Paperboat-owned services, configuration, credentials, keys, runtime state, and the prior installation while preserving Inbox payloads; any incomplete cleanup aborts before the token is consumed. It then installs and pairs through the returned installed binary without downloading a second artifact.

`pb install` installs the running executable without contacting a release server. Source/shared (custom) builds cannot check for or install updates (`custom_installation`). Official installations enable scheduled automatic updates by default: releases are downloaded ahead of the daily maintenance time (04:00 on the machine's local clock) and installed then. `pb update settings --auto=false` keeps availability checks but leaves downloads and installation to the manual `pb update` commands. Every downloaded replacement still requires TUF verification. Enrollment contacts the account server independently and does not download another runtime.

## Signing and maintenance

Keep TUF private keys out of the repository and runtime machines. Online role keys are protected GitHub environment secrets; root keys remain offline. The signer runs on the approved release workstation or in the explicitly authorized CI mode.

Use the signer for the canonical assets:

First create and validate the canonical artifact manifest and signed deployment
policy from the exact selected files. The policy revision passed to the signer must
match the plan's `policy_revision`.

```sh
go run ./tools/release-plan manifest \
  -version YYYY.MM.DD.X \
  -source-commit <40-or-64-char-commit> \
  -toolchain go1.27.5 \
  -artifacts /absolute/path/to/qualified-assets \
  -output /absolute/path/to/manifest.json

go run ./tools/release-plan plan \
  -manifest /absolute/path/to/manifest.json \
  -policy-revision 1 \
  -severity routine \
  -cohort-seed release-YYYY.MM.DD.X \
  -output /absolute/path/to/deployment-plan.json

go run ./tools/release-plan validate \
  -manifest /absolute/path/to/manifest.json \
  -plan /absolute/path/to/deployment-plan.json \
  -artifacts /absolute/path/to/qualified-assets

paperboat-tuf publish \
  -repository /absolute/path/to/tuf-production \
  -version YYYY.MM.DD.X \
  -artifacts /absolute/path/to/qualified-assets \
  -manifest /absolute/path/to/manifest.json \
  -deployment-plan /absolute/path/to/deployment-plan.json \
  -rollout-revision 1 \
  -severity routine

paperboat-tuf verify-published \
  -repository /absolute/path/to/tuf-production
```

`refresh`, `promote`, `pause`, and `quarantine` update signed TUF metadata only. Review and publish the complete metadata directory atomically. The origin remains metadata-only.

`promote`, `pause`, and `quarantine` mutate the single signed deployment policy
and require a strictly higher `-rollout-revision`. `promote` also requires
`-percentage 1..100`, raises every non-`general` cohort below that percentage to
it, sets `rollout_state=active` and is refused on a quarantined release; `pause` sets `paused`; and `quarantine`
sets `quarantined`. Automatic consumers are eligible only while the signed
state is active. The quarantine command does not use the release index's
cryptographic revocation flag.

Before publication, verify that the GitHub release contains every selected product asset plus `SHA256SUMS` and `SHA256SUMS.sig`, that each signed product URL points to that release, and that the origin's TUF target directory is empty.

## File schemas

Each release also publishes the three file schemas as assets, `policy.schema.json`, `recipe.schema.json` and `config-sync.schema.json`: the exact bytes of `pb policy schema`, `pb recipe schema` and `pb config sync schema` of that release, whose `$id` is `urn:paperboat:schema:<name>:<release>`. The server of the release serves the same schemas at `GET /v1/schemas/<name>`, without sign-in. A file's `"$schema"` key points at `https://github.com/<owner>/<repo>/releases/latest/download/<name>.schema.json` (always the Latest release) or at the same path under `releases/download/<release>/` to stay on one release. The schema files in the repository are generated from the Go types and carry no `$id`; the stamping is `schemagen.Release`.
