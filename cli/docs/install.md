# Install Paperboat

`pb` is one static executable. It runs on Linux (amd64, arm64), macOS (Apple Silicon) and
Windows (amd64, arm64). Install it on every computer you want to reach and on the ones you reach
them from; there is no separate client and server.

## Install and sign in

Linux and macOS:

```sh
curl -fsSL https://get.pprbt.dev | sh
```

Windows (PowerShell):

```powershell
irm https://get.pprbt.dev | iex
```

The installer puts `pb` on the machine, starts its background service, and signs the machine in. On a
computer with a browser it opens an approval page. On a server with no browser it prints a link and a short
code; open the link on any device and approve.

Paperboat installs once per computer and needs administrator rights to do it. On Linux and macOS the
installer asks for `sudo` (or `doas`) itself, so run the command above as your normal account; on Windows it
asks for administrator approval.

Check the result:

```sh
pb --version
pb auth status
pb doctor
```

## Add another machine without approving each one

```sh
pb machine add --name studio
```

This prints an install command for Linux/macOS and one for Windows (PowerShell). Both carry the same one-time token
in the environment (`PB_TOKEN`), never in the address. Run the one for the new machine within ten minutes (the default lifetime; `expires_at` is in
`pb machine add --json`). The token enrolls that one machine, then stops working.

## What the installer checks

The installer is one fixed script in the Paperboat repository (`cli/tools/install.sh`, `install.ps1`), published as
an asset of every release; the install address serves the Latest release's copy, and the site's "View install script"
link shows the same file at that release's tag. No Paperboat server takes part in the first install. It resolves the latest GitHub release, downloads `pb` with that release's
`SHA256SUMS` and `SHA256SUMS.sig`, and verifies the signature with the release key embedded in the script before it
trusts any hash. Then it checks the download against `SHA256SUMS` and refuses on any mismatch. `ssh-keygen` does the
verification; when it is missing the installer installs OpenSSH with your package manager (or the Windows OpenSSH
client) and never skips the check. Set `PB_VERSION` to install one release instead of the latest, and `PB_RECIPE` to
pair from a recipe. Once installed, `pb` verifies every later update against signed (TUF) release metadata, with
rollback protection. The technical contract is in [tuf-release.md](tuf-release.md).

The Windows executables are not Authenticode-signed; their trust comes from the release signature.
Windows SmartScreen may warn if you download `pb.exe` by hand in a browser. The PowerShell command above
does not trigger it.

## Where things go

| | Linux | macOS | Windows |
|---|---|---|---|
| `pb` command | `/usr/lib/paperboat/pb` (linked from `/usr/local/bin/pb`) | `/Library/Application Support/Paperboat/bin/pb` (linked from `/usr/local/bin/pb`) | `C:\Program Files\Paperboat` |
| Background service | `paperboatd.service`, a systemd system service | `com.pinksaucepasta.paperboatd`, a LaunchDaemon | a Windows service running as LocalSystem |
| State | `/var/lib/paperboat` | `/Library/Application Support/Paperboat` | `C:\ProgramData\Paperboat` |
| Manual pages | `/usr/local/share/man` (`man pb`, `man pb-tunnel-create`) | same | — |

A computer has one `pb`, one service, one enrollment and one update slot. The service starts at boot, so the
machine stays reachable when nobody is logged in.

The account that runs the install is the machine's **operator**. The Linux and macOS service runs as that
account, so terminals and file access through Paperboat have its permissions. Other accounts on the same
computer do not get their own installation or enrollment.

`pb status` and `pb wait` start the service if it is not running and wait up to 30 seconds. Details are in
[operations.md](operations.md).

## Install a build you already have

```sh
./pb install
```

`pb install` installs the executable you run, without contacting a release server, in the locations above. It
asks for administrator rights when it needs them. A custom (source) build can be installed this way but
cannot check for or install updates.

## Updates

Official installations update themselves: a release is downloaded ahead of 04:00 on the machine's clock
and installed then, keeping your terminals and sessions. `pb update` updates now, `pb update status`
shows where it stands, and `pb update settings --auto=false` keeps the availability check but leaves
installing to you. Running the install command again upgrades in place and keeps your enrollment and
settings.

## Repair

Run `pb doctor`. On a paired Windows computer `pb doctor --repair` also re-registers the Windows
service (administrator approval required); on Linux and macOS it changes nothing, and the service is
reinstalled the next time a command needs it. If a machine says it is signed out, `pb login` signs it in
again.

On a Mac, install, `pb pair`, `pb setup` and `pb login` ask for the certificate approval themselves (an
administrator password, then the prompt on the Mac's screen, which waits 2 minutes). If it was cancelled or
ignored, or it could not be shown (nobody signed in at the screen, no terminal), install still finishes and
says why browser HTTPS isn't set up; `pb status` and `pb doctor` say it isn't set up. Run
`pb trust` (on a Mac, while at its screen) to show the prompt again. It changes nothing else, and says
"Browser HTTPS is already set up" when there is nothing to do.

## Uninstall

```sh
pb uninstall
```

It asks `Remove Paperboat from this computer? [y/N]`, then removes the service, the
binaries, the credentials, the configuration and the runtime state. Your Paperboat Inbox and the files in
it are kept. For scripts, pass `--yes`.
The machine stays in your account until you remove it with `pb machine revoke <machine>` or in the
dashboard.

## Running Paperboat in a container

See [../deploy/self-hosted/README.md](../deploy/self-hosted/README.md).
