# app

## What it is

The Paperboat app for Android: terminals on your machines, files to and from their Inboxes, and access to them
from other apps through a VPN. It is a Flutter app with a native Android layer and pb's Go peer client as its core.

## How it works

```
Flutter UI (lib/)  ──  Kotlin (android/)  ──  Go core (../cli/appcore, built with gomobile)
                              │
                              └── terminal view on libghostty-vt
```

- The app signs in with the device-code flow. It hosts nothing and never becomes a machine.
- The VPN gives each machine an address `100.127.x.y`, the same `x.y` as its `127.100.x.y` address on a computer,
  with DNS and the HTTPS gateway at `100.127.0.1`.
- [CONTRACT.md](CONTRACT.md) lists the layers and every call between them.

## Run it

APKs are built by CI only: `.github/workflows/app.yml` on `feat/mobile-app*` branches, or by hand with
`workflow_dispatch`. Release builds come from `release.yml`. Both use `.github/actions/android-apk`, which:

1. builds `libghostty-vt.so` for each ABI (`tools/build-libghostty-android.sh`, with zig),
2. builds the Go core into `android/app/libs/core.aar` (`tools/build-core.sh`, with gomobile),
3. builds one universal APK for arm64 and x86_64.

A branch build is signed with the Android debug key and published as the artifact `paperboat-android-apk`. A release
is signed with Paperboat's own key (`tools/sign-apk.sh`) and shipped as `app-release.apk` with a line in
`SHA256SUMS`. `tools/version-code.sh` turns the release tag into the version code, so it rises with every release.
An APK signed with one key cannot update one signed with the other. Every release must be signed with the same key.

### Changes to the terminal library

`libghostty-vt` is Ghostty's terminal core, built from source at the revision in `native/libghostty-vt/VERSION`
with the patches in `native/libghostty-vt/patches/` applied first:

| Patch | What it does and why |
|---|---|
| `0001-link-android-libvt-with-libc` | Links the Android library with libc, which it needs without SIMD, and leaves out the stderr logger, which is of no use in an app. |
| `0002-align-android-libvt-to-16kb-pages` | Aligns the library to 16 KB pages, which Android 15 and later require. |
| `0003-fetch-aro-from-ghosttys-mirror` | Fetches one build dependency (aro) from Ghostty's own mirror: Zig would otherwise take it from Codeberg and crash when that fails. |

## Test it

```sh
flutter test                                   # widget and unit tests in test/
flutter analyze
dart format .
cd ../cli && go test -race ./appcore/          # the Go core
```

CI also runs the Kotlin tests in `android/app/src/test/`, `tools/test-terminal-resize.sh` (recorded Windows terminal
output replayed through the library) and `integration_test/screens_test.dart`, which drives every screen on an
emulator with a fake core and uploads screenshots.

## Settings

Values are built in, from repository variables in CI and never from code:

| `--dart-define` | Meaning |
|---|---|
| `PAPERBOAT_SERVER_URL` | The control plane the app starts with. |
| `PAPERBOAT_MOBILE_DSN` | Error reporting; empty turns it off. |
| `PAPERBOAT_RELEASE` | The version the app reports. |
| `PAPERBOAT_APP_DOWNLOAD_URL` | Where the update banner's button goes. |

The Go core also takes `PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN`, the local access domain of self-hosted servers; a
release build fails without it. 32-bit ARM devices and iOS are not supported.

## Layout

| Path | What |
|---|---|
| `lib/core/` | the Dart side of the calls into the native layer |
| `lib/state/` | app state |
| `lib/ui/` | screens |
| `lib/theme/`, `lib/widgets/` | look and shared widgets |
| `android/app/src/main/kotlin/` | VPN, Keystore, notifications and the terminal view |
| `native/` | the terminal library's headers, patches and C++ tests |
| `test/`, `integration_test/` | tests, with the fake core |
| `tools/` | build scripts: Go core with gomobile, the terminal library, signing, version code |

## Licence

MIT, see [LICENSE](../LICENSE). Ghostty's headers keep their own
[licence](native/libghostty-vt/LICENSE); other notices are in [THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md).
