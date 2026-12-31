# Third-party notices

Paperboat's own licenses are in [LICENSE](LICENSE). This file lists third-party code and assets
that ship inside the console and the site, beyond what a package manager installs and licenses
by itself. Go dependency licenses are checked by `tools/verify-licenses.sh cli` and
`tools/verify-licenses.sh server`; the Tailscale-derived sources are in
[cli/upstream/NOTICE.md](cli/upstream/NOTICE.md).

| What | Where it ships | License | Source |
|---|---|---|---|
| Ghostty VT core, built as WebAssembly (`ghostty-vt-0.6.1.wasm`, identical to the `@wterm/ghostty` 0.6.1 package file) | `console/public/terminal/` | Ghostty: MIT. `@wterm/ghostty` package: Apache-2.0 | <https://ghostty.org>, <https://github.com/vercel-labs/wterm> |
| `@wterm/dom` 0.6.1 with cells aligned to device pixels and search from the newest match | `console/patches/`, applied at install | Apache-2.0 | <https://github.com/vercel-labs/wterm> |
| `wasm_exec.js` (Go runtime shim for WebAssembly, copied from the Go toolchain by the build scripts, not committed) | `console/public/terminal/`, `console/public/environment-vault/` | BSD-3-Clause (The Go Authors) | <https://go.dev> |
| Phosphor icons (`@phosphor-icons/react`; SVGs from `@phosphor-icons/core` inlined by the site) | console, marketing | MIT | <https://github.com/phosphor-icons> |
| Figtree, Geist, JetBrains Mono (variable fonts: self-hosted from `@fontsource-variable/*` on the site, fetched at build by `next/font/google` in the console) | marketing, console | SIL Open Font License 1.1 | <https://fontsource.org>, <https://fonts.google.com> |
| Figtree, Geist, JetBrains Mono (variable TTFs, from the Google Fonts repository for Figtree and Geist and the 2.304 release for JetBrains Mono; licence texts next to the fonts) | `mobile/assets/fonts/` (bundled in the Android app) | SIL Open Font License 1.1 | <https://github.com/google/fonts>, <https://github.com/JetBrains/JetBrainsMono> |
| Phosphor icon fonts (`Phosphor.ttf`, `Phosphor-Fill.ttf`, taken from `phosphor_flutter` 2.1.0; code points in `mobile/lib/theme/icons.dart`; licence text next to the fonts) | `mobile/assets/fonts/` (bundled in the Android app) | MIT | <https://github.com/phosphor-icons/phosphor-flutter> |
| `material_ui` 1.14.0, `animations` 3.0.0 and `shared_preferences` 2.5.6 (Flutter packages) | Android app (`mobile/`) | BSD-3-Clause (The Flutter Authors) | <https://pub.dev/packages/material_ui>, <https://pub.dev/packages/animations>, <https://pub.dev/packages/shared_preferences> |
| shadcn/ui component sources (generated into `packages/ui/components/ui`) and Base UI | console, admin | MIT | <https://github.com/shadcn-ui/ui>, <https://github.com/mui/base-ui> |
| CodeMirror 6 (`@codemirror/*`, `@lezer/*`, `codemirror`, `crelt`, `style-mod`, `w3c-keyname`, `@marijn/find-cluster-break`) through `@uiw/react-codemirror` 4.25.14 | console: the editor of a request that is changed and replayed | MIT | <https://codemirror.net>, <https://github.com/uiwjs/react-codemirror> |
| `react-json-view-lite` 2.5.0 | console: JSON bodies as a tree | MIT | <https://github.com/AnyRoad/react-json-view-lite> |
| BBRv1 congestion sender, adapted from Hysteria (`core/internal/congestion/bbr`), itself a port of Chromium's QUIC BBR | `internal/congestion/bbr/` of the fork `github.com/pinksaucepasta/quic-go` (linked into `pb`, relay and edge) | MIT (Hysteria); BSD-3-Clause (Chromium) | <https://github.com/apernet/hysteria>; full texts in `internal/congestion/bbr/NOTICE.md` of the fork |
| NetBird's debug-bundle anonymizer (`client/anonymize`, with Paperboat's domains as the protected ones) | `cli/internal/anonymize/` (linked into `pb`) | BSD-3-Clause (NetBird GmbH & Authors); full text in `cli/internal/anonymize/LICENSE` | <https://github.com/netbirdio/netbird> |
| T3 Code device-kind tables (SMBIOS chassis types, virtualization markers, Apple product names) | `cli/internal/devicedetect/` (linked into `pb`) | MIT (Copyright (c) 2026 T3 Tools Inc.) | <https://github.com/pingdotgg/t3code> |
| T3 Code Android terminal (`apps/mobile/modules/t3-terminal`: JNI bridge, snapshot decoder, canvas view, IME and replay-buffer code, ported to a Flutter platform view) | `mobile/android/app/src/main/{kotlin/cloud/paperboat/app/terminal,cpp}`, `mobile/tool/build-libghostty-android.sh` and its patches | MIT (T3 Tools) | <https://github.com/pingdotgg/t3code> |
| Tailscale's Android app (`NetworkChangeCallback.kt`: which network the phone uses) | `mobile/android/app/src/main/kotlin/cloud/paperboat/app/core/NetworkWatcher.kt` | BSD-3-Clause (Tailscale Inc & AUTHORS); full text in `cli/upstream/licenses/tailscale-LICENSE.txt` | <https://github.com/tailscale/tailscale-android> |
| libghostty-vt (Ghostty VT core, revision `573c4a21e02311ae87844af26b6a7a179f82858e`): C headers vendored in `mobile/native/libghostty-vt`, `libghostty-vt.so` built from source in CI for the Android app | `mobile/native/libghostty-vt/`, the Android APK | MIT (Mitchell Hashimoto, Ghostty contributors); full text in `mobile/native/libghostty-vt/LICENSE` | <https://github.com/ghostty-org/ghostty> |
| JetBrains Mono (Regular, Bold, Italic, Bold Italic, v2.304) | `mobile/android/app/src/main/assets/fonts/`, the Android APK | SIL Open Font License 1.1; full text in `mobile/android/app/src/main/assets/fonts/OFL.txt` | <https://github.com/JetBrains/JetBrainsMono> |
| `sentry_flutter` 10.7.0 (with the Sentry Android SDK it bundles): error reports to GlitchTip project "mobile" | Android app (`mobile/`) | MIT (Sentry) | <https://github.com/getsentry/sentry-dart> |
| gomobile (`golang.org/x/mobile` bind, pinned in `mobile/tool/build-core.sh`): Java bindings for the Go core | `core.aar` in the Android APK | BSD-3-Clause (The Go Authors) | <https://github.com/golang/mobile> |
| AndroidX Core (`androidx.core:core-ktx` 1.17.0: FileProvider) | Android app (`mobile/android/`) | Apache-2.0 | <https://developer.android.com/jetpack/androidx/releases/core> |
| The IEEE Registration Authority's public lists of MAC address blocks (MA-L, MA-M, MA-S), shortened to maker names by `cli/tools/mkmakers.py` | `cli/internal/lanscan/makers.bin` (inside `pb`) | Facts published by the IEEE without a licence text; not Wireshark's GPL file | <https://standards-oui.ieee.org> |
| `github.com/elimity-com/scim` (pinned to commit `8fd06e39fd23`) with `github.com/scim2/filter-parser`, `github.com/q-uint/xsd-datetime` and `github.com/q-uint/parser`: reads and checks SCIM requests | the server (`server/ee/teamidentity`) | MIT (Elimity NV, Quint Daenen); `q-uint/parser`: Apache-2.0 | <https://github.com/elimity-com/scim>, <https://github.com/scim2/filter-parser>, <https://github.com/q-uint> |

When a new vendored file or asset is added, add its row here in the same commit.
