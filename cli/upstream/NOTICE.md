# Upstream notices

Code and tables taken from other projects keep their own licence. Every text in `licenses/` is listed here, and all of
them are written into the notices `pb` carries (`pb version --licenses`; `shared/notices/gen -extra 'upstream/licenses/*'`).

| Text in `licenses/` | Covers | Where |
| --- | --- | --- |
| `tailcat-LICENSE.txt` (BSD 3-Clause) | code adapted from [Tailcat](https://github.com/tailscale/tailcat) at `5a83b9f9e119aad6b558cbc122d94efdca87452d` | `../internal/peertransport/mesh/` |
| `tailscale-LICENSE.txt`, `tailscale-PATENTS.txt` (BSD 3-Clause and Tailscale's patent grant) | [Tailscale](https://github.com/tailscale/tailscale)'s code: the files under its copyright, and the Android app's `NetworkWatcher.kt` | `../internal/peertransport/mesh/`, `app/` |
| `t3code-LICENSE.txt` (MIT) | device-kind tables and terminal view code from [T3 Code](https://github.com/pingdotgg/t3code) | `../internal/devicedetect/`, `app/` |
| `wireguard-wfp-LICENSE.txt` (MIT) | Windows Filtering Platform binding from [WireGuard for Windows](https://git.zx2c4.com/wireguard-windows/) | `../internal/machineguard/wfp/` |
| `mathutil-LICENSE.txt` (BSD 3-Clause) | the `modernc.org/mathutil` module, whose licence the checker cannot classify | a dependency |
| `segmentio-asm-LICENSE.txt` (MIT-0) | the `github.com/segmentio/asm` module, whose licence the checker cannot classify | a dependency |

The NetBird anonymizer's licence stands beside its code, in
[`../internal/anonymize/LICENSE`](../internal/anonymize/LICENSE) (BSD 3-Clause).

Other Go modules' licences are collected from the modules themselves. The two classifier exceptions are recorded in
[license-exceptions.json](license-exceptions.json): the verifier checks the selected module version and both the
recorded and downloaded licence's SHA256 before it skips classification, so an upgrade or a replacement needs review.
