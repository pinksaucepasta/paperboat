# Paperboat for Android

A Flutter app with a native Android layer and the Go peer client as its core. The phone signs in with the
device-code flow as a "phone" (it hosts nothing and never becomes a machine), opens terminals on machines, sends
files to their Inbox and receives files into its own, and reaches machines from other apps through a VPN at
`100.127.x.y` (the same `x.y` as the machine's `127.100.x.y` slot on a laptop), with DNS and the HTTPS gateway at
`100.127.0.1`.

The layers and the exact calls between them are in [CONTRACT.md](CONTRACT.md).

## Build

APKs are built by CI only (`.github/workflows/mobile.yml`, on `feat/mobile-app` and `feat/mobile-app-**`
branches and by hand with workflow_dispatch); never on shared or production hosts. The `apk` job:

1. builds `libghostty-vt.so` for each ABI (`tool/build-libghostty-android.sh`, zig),
2. builds the Go core into `android/app/libs/core.aar` (`tool/build-core.sh`, gomobile, stamped `dev-<sha>`),
3. builds one universal release APK (arm64 and x86_64) with the build-time values below,
4. uploads the Dart debug symbols and the R8 map to GlitchTip project `mobile`,
5. runs the Kotlin JVM tests and publishes artifact `paperboat-android-apk` (`app-release.apk` + `SHA256SUMS`).

Build-time values (`--dart-define`), from repository variables, never from code:
`PAPERBOAT_SERVER_URL` (`vars.PAPERBOAT_DEFAULT_SERVER_URL`), `PAPERBOAT_MOBILE_DSN` (`vars.SENTRY_DSN_MOBILE`,
empty turns error reporting off) and `PAPERBOAT_RELEASE`. Symbol upload uses secret `GLITCHTIP_MOBILE_UPLOAD_TOKEN`.

The alpha APK is signed with the Android debug key: it installs by sideloading ("Install unknown apps"), and a
build signed with a release key cannot update it in place.

## Tests

- `flutter test` (widget and unit tests, `test/`), `dart format`, `flutter analyze`: the `flutter` job.
- Go core: `go test -race ./mobile/` in `cli/`: the `go` job, plus vet for `GOOS=android`.
- Kotlin terminal JVM tests (`android/app/src/test/`): the `apk` job.
- End to end: the `e2e` job runs the release APK on an emulator against a real server, managed edge and two machines
  (`server/internal/app` `TestE2EAndroidStack`, driven by `tools/android-e2e/run.sh` and `drive.py`): sign-in, VPN, the
  gateway page, machine ports, the CA, a terminal, a file send, machine details and the gateway error page. Artifact
  `paperboat-android-e2e` holds `flows.md` (pass/fail per flow), a screenshot and log excerpt per flow, and the
  logcat, server, edge and machine logs. Not automated: Android's Settings "Install a certificate" picker (the saved CA goes
  into the user store with adb, marked "emulator shortcut" in the table).

## Not supported yet

32-bit ARM phones (armeabi-v7a): the Go core does not build for 32-bit, like pb. iOS and iPadOS need a Mac and a
paid Apple developer account. The VPN carries TCP only (UDP to machines is
refused; DNS is answered locally).
