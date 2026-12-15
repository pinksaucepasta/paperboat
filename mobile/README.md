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
- End to end and screenshots: the `e2e` job runs the release APK on an emulator (reactivecircus/android-emulator-runner)
  against a real server, managed edge and two machines (`server/internal/app` `TestE2EAndroidStack`), drives the app and
  Chrome with Maestro flows (`tools/android-e2e/flows`) and writes `flows.md`: sign-in, VPN and its notification and tile, the
  gateway page, machine ports, the CA, a terminal, a file send, machine details, the error page, the same with the VPN off
  and with the edge stopped. The same flows take one screenshot per screen in light, dark and wallpaper colours: artifact
  `paperboat-android-screens-<sha>` (all of them, with the flow table in `paperboat-android-e2e`). Android's Settings
  certificate install is driven; when it does not finish, adb installs the saved CA and the row says "emulator shortcut".
- Screens on an emulator: `integration_test/screens_test.dart` runs the app on the fake core (`test/fake_core.dart`),
  visits every redesigned screen in light, dark and wallpaper colours and screenshots it (`flutter drive
  --driver=test_driver/integration_test.dart --target=integration_test/screens_test.dart`). The `apk` job uploads the
  PNGs as the `paperboat-android-screens` artifact; review them before a phone test.

## Not supported yet

32-bit ARM phones (armeabi-v7a): the Go core does not build for 32-bit, like pb. iOS and iPadOS need a Mac and a
paid Apple developer account. The VPN carries TCP only (UDP to machines is
refused; DNS is answered locally).
