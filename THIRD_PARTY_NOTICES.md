# Third-party notices

Paperboat's own licences are in [LICENSE](LICENSE). This is the list of other people's code and assets that are **copied into this repository or changed
by us**. Libraries that a package manager installs are not listed here.

Every download carries the full licence texts of everything in it, written by its build:

| Download | Where the texts are |
|---|---|
| `pb`, `pbh` | `pb version --licenses`, `pbh version --licenses` |
| images of the server, relay and edge | `/usr/share/licenses/paperboat/THIRD_PARTY.txt` |
| console, admin panel, website, status page | `/third-party-notices.txt` |
| Android app | About, Open-source licenses |

## Code in this repository

| What | Where | Ships in | Licence | Text | Source |
|---|---|---|---|---|---|
| Tailscale: relay protocol and peer connections | `shared/derpquic/`, `cli/internal/peertransport/mesh/`; see [cli/upstream/NOTICE.md](cli/upstream/NOTICE.md) | `pb`, relay, Android app | BSD-3-Clause | [text](cli/upstream/licenses/tailscale-LICENSE.txt) | <https://github.com/tailscale/tailscale> |
| Tailscale for Android: which network the phone uses | `app/android/…/core/NetworkWatcher.kt` | Android app | BSD-3-Clause | [text](cli/upstream/licenses/tailscale-LICENSE.txt) | <https://github.com/tailscale/tailscale-android> |
| WireGuard for Windows: firewall calls | `cli/internal/machineguard/wfp/` | `pb` | MIT | [text](cli/upstream/licenses/wireguard-wfp-LICENSE.txt) | <https://git.zx2c4.com/wireguard-windows> |
| NetBird: removing personal data from a bug report | `cli/internal/anonymize/` | `pb` | BSD-3-Clause | [text](cli/internal/anonymize/LICENSE) | <https://github.com/netbirdio/netbird> |
| T3 Code: kinds of computers | `cli/internal/devicedetect/` | `pb` | MIT | [text](cli/upstream/licenses/t3code-LICENSE.txt) | <https://github.com/pingdotgg/t3code> |
| T3 Code: terminal view for Android | `app/android/…/terminal/`, `app/android/…/cpp/`, `app/native/libghostty-vt/patches/` | Android app | MIT | [text](app/assets/licenses/t3code.txt) | <https://github.com/pingdotgg/t3code> |
| Ghostty: terminal core, C headers | `app/native/libghostty-vt/`; the library is built from source | Android app | MIT | [text](app/native/libghostty-vt/LICENSE) | <https://github.com/ghostty-org/ghostty> |
| Ghostty: terminal core as WebAssembly, from `@wterm/ghostty` 0.6.1 | `console/public/terminal/ghostty-vt-0.6.1.wasm` | console | MIT, Apache-2.0 | [text](packages/ui/licenses/ghostty.txt) | <https://github.com/ghostty-org/ghostty>, <https://github.com/vercel-labs/wterm> |
| `wasm_exec.js`, the Go runtime for WebAssembly, copied from the Go release by the build | `console/public/terminal/`, `console/public/environment-vault/` | console | BSD-3-Clause | with the Go libraries | <https://go.dev> |
| `@wterm/dom` 0.6.1, changed by a patch | `console/patches/` | console | Apache-2.0 | with the package | <https://github.com/vercel-labs/wterm> |
| shadcn/ui components | `packages/ui/components/ui/` | console, admin panel | MIT | in the download | <https://github.com/shadcn-ui/ui> |

## Code in our forks

| What | Where | Ships in | Licence | Text | Source |
|---|---|---|---|---|---|
| BBR congestion control, from Hysteria, which ported it from Chromium | `internal/congestion/bbr/` of [our quic-go](https://github.com/paperboat-oss/quic-go) | `pb`, relay, edge | MIT, BSD-3-Clause | `NOTICE.md` in that folder | <https://github.com/apernet/hysteria> |
| quic-go and Tailscale, with our changes | [quic-go](https://github.com/paperboat-oss/quic-go), [tailscale](https://github.com/paperboat-oss/tailscale) | `pb`, relay, edge, Android app | MIT; BSD-3-Clause | `LICENSE` of each fork | <https://github.com/quic-go/quic-go>, <https://github.com/tailscale/tailscale> |

## Fonts, icons and data

| What | Where | Ships in | Licence | Text | Source |
|---|---|---|---|---|---|
| Figtree | `app/assets/fonts/`; web: `@fontsource-variable/figtree`, Google Fonts at build time | Android app, all web pages | OFL-1.1 | [text](packages/ui/licenses/OFL-Figtree.txt) | <https://github.com/erikdkennedy/figtree> |
| Geist | web: `@fontsource-variable/geist` | all web pages | OFL-1.1 | with the package | <https://github.com/vercel/geist-font> |
| JetBrains Mono 2.304, and a part of it with the symbols terminals use | `app/assets/fonts/`, `app/android/app/src/main/assets/fonts/`, `packages/ui/styles/fonts/` | Android app, all web pages | OFL-1.1 | [text](app/assets/fonts/OFL-JetBrainsMono.txt) | <https://github.com/JetBrains/JetBrainsMono> |
| Simple Icons: marks of operating systems and GitHub, which stay trademarks of their owners | `app/assets/icons/`, `console/components/os-logos.tsx`, `marketing/src/site.ts` | Android app, console, website | CC0-1.0 | [text](app/assets/icons/LICENSE-simple-icons.txt) | <https://simpleicons.org> |
| "Topography" by Steve Schoger, Hero Patterns | `packages/ui/styles/topography.svg`, `shared/errorpage/topography.png` | console, admin panel, error pages | MIT | from the `hero-patterns` package | <https://heropatterns.com> |
| Makers of network devices, from the public lists of the IEEE | `cli/internal/lanscan/makers.bin`, made by `cli/tools/mkmakers.py` | `pb` | published without a licence |  | <https://standards-oui.ieee.org> |

## Libraries of the Android app that no generated list names

| What | Where | Ships in | Licence | Text | Source |
|---|---|---|---|---|---|
| AndroidX Core and CustomView | `app/android/app/build.gradle.kts` | Android app | Apache-2.0 | [text](app/assets/licenses/android.txt) | <https://developer.android.com/jetpack/androidx> |
| UnifiedPush embedded FCM distributor | `app/android/app/build.gradle.kts` | Android app | Apache-2.0 | [text](app/assets/licenses/android.txt) | <https://unifiedpush.org> |
| Sentry SDK for Android, in `sentry_flutter` | `app/pubspec.yaml` | Android app | MIT | with the package | <https://github.com/getsentry/sentry-java> |
| gomobile bindings | `app/tools/build-core.sh` | Android app | BSD-3-Clause | with the Go libraries | <https://github.com/golang/mobile> |

## Adding something

When you copy or change a file of somebody else, keep its copyright notice, add its licence text beside it or in the folder above, and add its row here in
the same commit. Code under the GPL or AGPL of others cannot go into the MIT parts.
