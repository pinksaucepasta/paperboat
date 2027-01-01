# Paperboat for Android

A Flutter app with a native Android layer and the Go peer client as its core. The app signs in with the
device-code flow as an "app" (it hosts nothing and never becomes a machine), opens terminals on machines, sends
files to their Inbox and receives files into its own, and reaches machines from other apps through a VPN at
`100.127.x.y` (the same `x.y` as the machine's `127.100.x.y` slot on a laptop), with DNS and the HTTPS gateway at
`100.127.0.1`.

The layers and the exact calls between them are in [CONTRACT.md](CONTRACT.md).

## Build

APKs are built by CI only (`.github/workflows/app.yml`, on `feat/mobile-app` and `feat/mobile-app-**`
branches and by hand with workflow_dispatch); never on shared or production hosts. The `apk` job:

1. builds `libghostty-vt.so` for each ABI (`tools/build-libghostty-android.sh`, zig),
2. builds the Go core into `android/app/libs/core.aar` (`tools/build-core.sh`, gomobile, stamped `dev-<sha>`),
3. builds one universal APK (arm64 and x86_64) with the build-time values below,
4. runs the Kotlin JVM tests and publishes artifact `paperboat-android-apk` (`app-debug-key.apk` + `SHA256SUMS`).

Build-time values (`--dart-define`), from repository variables, never from code:
`PAPERBOAT_SERVER_URL` (`vars.PAPERBOAT_DEFAULT_SERVER_URL`), `PAPERBOAT_MOBILE_DSN` (`vars.SENTRY_DSN_MOBILE`,
empty turns error reporting off) and `PAPERBOAT_RELEASE`. The Go core also gets
`PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN`, the domain servers of people's own have by default (`tools/build-core.sh`; a
release fails without it); the APK build also sets `PAPERBOAT_APP_DOWNLOAD_URL` (the latest release's APK in the
building repository), which the update banner's button opens. Errors name their file and line by
themselves (no split debug info, no renaming by R8): the app also reports to servers of people's own, which have no symbols of ours.

Both workflows build through `.github/actions/android-apk`. A branch build is signed with the Android debug key and named
for it. A release tag's build (`release.yml`) is signed with Paperboat's own key by `tools/sign-apk.sh`, in a job of its own,
and is the release asset `app-release.apk` with a line in `SHA256SUMS`. That script fails without the key, and checks the
certificate against `android/release-cert.sha256` and the version. The version code comes from the release tag
(`tools/version-code.sh`: 2026.12.22.3 is 261222003), so it rises with every release. An APK signed with one key cannot
update one signed with the other: uninstall a branch build before installing a release. Every later release must be signed
with the same key; losing it means every user has to reinstall.

## Tests

- `flutter test` (widget and unit tests, `test/`), `dart format`, `flutter analyze`: the `flutter` job.
- Go core: `go test -race ./appcore/` in `cli/`: the `go` job, plus vet for `GOOS=android`.
- Terminal resizing on Windows machines: `tools/test-terminal-resize.sh` replays recorded ConPTY output through the
  app's emulator library: the `apk` job.
- Kotlin terminal JVM tests (`android/app/src/test/`): the `apk` job.
- Screens on an emulator: `integration_test/screens_test.dart` runs the app on the fake core (`test/fake_core.dart`),
  visits every redesigned screen in light, dark and wallpaper colours and screenshots it (`flutter drive
  --driver=test_driver/integration_test.dart --target=integration_test/screens_test.dart`). The `apk` job uploads the
  PNGs as the `paperboat-android-screens` artifact; review them before a phone test.

## Not supported yet

32-bit ARM devices (armeabi-v7a): the Go core does not build for 32-bit, like pb. iOS and iPadOS need a Mac and a
paid Apple developer account. The VPN carries TCP and UDP; ping does not work.
