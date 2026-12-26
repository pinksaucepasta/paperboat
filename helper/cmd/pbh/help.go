package main

import (
	"flag"
	"fmt"
	"io"
	"strings"
)

// topHelp is what `pbh help` prints: every command, including the ones the service runs itself.
var topHelp = `pbh installs and manages your own Paperboat on this host.

Usage: pbh <command> [flags]

Parts: ` + strings.Join(everyPart, ", ") + ` (the database when pbh runs it).

Commands:
  install         add this machine with an install command, or upgrade the node that runs here
  setup           ask what to set up here, or show the settings to change (also plain pbh)
  apply           make this machine what /etc/paperboat/paperboat.env says (--check only checks)
  restore         bring Paperboat back from a backup, or take it back in time (--to)
  admin link      print a one-time link into the admin panel, for the first or a locked-out admin
  admin machine   print the install command for the machine of the console, admin panel or watcher
  maintenance     on, off or status: nothing works for users while it is on, and everything says why
  status          show the paperboat-selfhost service state
  logs            show the logs of the parts here, or of one (--follow, --since, --lines)
  journal         size the host journal that keeps the logs (install runs it too)
  restart         restart the service, or only one part
  update          update pbh and what it runs here to the latest (or --to) signed release
  update-apply    run an update the dashboard requested (its Update button starts this)
  doctor          check that the parts here run and that tunnel ports are reachable
  uninstall       remove the service and containers
  serve           run the node in the foreground (the systemd unit runs this)
  check-host      check that this operating system and architecture are supported
  version         print the pbh version

Run pbh <command> --help for a command's description and flags.
Add --debug to any command to also print its structured diagnostic records.
pbh reports its own errors to Paperboat. Add --no-telemetry to a command to send it none; setup, install and restore keep that as
PAPERBOAT_TELEMETRY=off in /etc/paperboat/paperboat.env.
`

// commandHelp is the paragraph printed above a command's flags by `pbh <command> --help`.
var commandHelp = map[string]string{
	"install": `Add this machine to Paperboat as a node, or upgrade the node that runs here. There is one way to add one: copy the install
command and run it on the machine. For your workspace it is in the console (Network, your region, Add node); for a
Paperboat of your own, in its admin panel (Regions, the region, Add node). The command carries --api and a join token that works once, for one
hour. The node gets its region and name from it, and what it runs is chosen where the command came from. Run the command again when it
was cut off. On a machine that has a node, pbh install upgrades it in place and keeps its data (pbh update does that with the
newest release). For a Paperboat of your own use pbh setup. Needs root (it re-runs itself with sudo) unless --no-service is given.`,
	"setup": `Ask what this machine becomes: your own Paperboat, one restored from a backup, or a part of one. The answers go into
/etc/paperboat/paperboat.env. Run it again to go on where you stopped, or to change a line. Needs a terminal and root (it
re-runs itself with sudo).`,
	"apply": `Make this machine what the settings file /etc/paperboat/paperboat.env says: the parts named in
PAPERBOAT_PARTS, with the settings of the server and of pbh in one file. KEY=VALUE lines with # comments, owner root,
mode 0600; a secret is NAME=value or NAME_FILE=<path>, and containers get only its path. A name nobody knows is
refused. The new server checks the file before anything changes; then it starts beside the serving one (see pbh update
--help). --server-image REF rolls out a server build that is not a signed release. --check says whether the settings are good and what would change, and changes nothing.
Needs root (it re-runs itself with sudo).
Examples:
  pbh apply --check
  pbh apply
  pbh apply --server-image registry.example.test/paperboat/server@sha256:<digest> --hold 10m`,
	"logs": `Show the logs of the parts on this machine. Name one (` + partWords + `), or none
for all of them, each line marked with its part. --lines (default 200, at most 10000) bounds what is read and --since
(for example 10m) the containers' lines; the database's log is a file, so only --lines bounds it. --follow keeps
streaming until interrupted. Needs root (it re-runs itself with sudo).
Examples:
  pbh logs --since 1h server
  pbh logs --follow relay`,
	"journal": `Size the host journal that keeps the containers' logs, the way pbh install and update do: logs are capped by
size only (the oldest lines go first, with no age limit) and the journal never takes its disk below a free-space
floor. PAPERBOAT_LOG_MAX_SIZE (default 32G) sets the cap and PAPERBOAT_LOG_KEEP_FREE (default 10G) the floor, both in
the settings file; a value set once is kept. Logs survive every container recreate: read them with
journalctl -t paperboat-edge (or -server, and so on). Named a part (` + partWords + `), it also prints
that container's Docker logging as JSON; the database has no container and keeps its own log. Needs root (it re-runs
itself with sudo).
Examples:
  pbh journal edge`,
	"restore": `On a new machine: bring a Paperboat back from the backups pbh made, or from a database that somebody else runs and
restored. It asks where they are and for the recovery key, installs the version that made the backup, starts the server and
checks it before the restore counts; only then this machine takes over. Switch the old machine off first. Without questions:
--from names a file with the PAPERBOAT_BACKUP_TO_ settings of the place, or with PAPERBOAT_DATABASE_DSN.
On a machine that runs Paperboat, --to takes its database back in time. The present one comes back when the server does not
work with the earlier one, and is kept for a week otherwise. Files are not part of either. Needs root (it re-runs itself with sudo).
Examples:
  pbh restore
  pbh restore --to '2026-12-22 14:30'`,
	"admin link": `Print a one-time link into the admin panel: for the first admin while there is none, otherwise for an admin who is
locked out. It works once, for one hour. Run it on the machine of the server. Needs root (it re-runs itself with sudo).`,
	"admin machine": `Print the command that adds another machine for the console, the admin panel or the watcher, as "Add a machine" in the
admin panel does: for when the admin panel itself goes there. It works once, for one hour. Run it on the machine of the server.
Needs root (it re-runs itself with sudo).
Example:
  pbh admin machine console,admin`,
	"maintenance": `Switch maintenance on or off, or show it. While it is on nothing works for users, and the console, pb and tunnels say
why; it never ends by itself. When the database does not answer, on works for the server of this machine alone and says so. Run it on
the machine of the server. Needs root (it re-runs itself with sudo).
Examples:
  pbh maintenance on --text "We move to a new machine." --until 2h
  pbh maintenance off`,
	"restart": `Restart the paperboat-selfhost service, or only one part when named (` + partWords + `);
restart waits until a named container runs. Needs root (it re-runs itself with sudo).
Examples:
  pbh restart
  pbh restart edge`,
	"update": `Update this host to the newest signed release, the same way the dashboard's Update button does: the
release is downloaded and verified against the signed release metadata before anything changes, and the
previous version is restored (with the exact error shown) when the new one fails its health check. Shows
the current and the new version and asks to confirm on a terminal; --yes skips the question; --to VERSION takes that signed
release instead (an older one goes back). Needs root (it re-runs itself with sudo).
On a server installation the new server starts beside the serving one, with no gap for users:
  1. the new server's own configuration check with the settings file, before anything changes; going
     back to an older server is refused when a post-deployment migration it predates has run, unless a schema-skew
     check passed for the pair (--schema-skew-ok);
  2. the restore point (UTC) is printed and kept in the status, then pre-deployment migrations only;
  3. the new server starts beside the serving one; requests with the header Paperboat-Route: next reach it
     while it is healthy, and 5%, 25%, 50% of new clients, then all (--steps), each step a proxy reload holding
     2m (--hold): a step moves on only when the new server stayed ready and answered no request with a 5xx;
  4. at 100% the previous server drains and stops; only then the post-deployment migrations run.
A red step sends every request back to the previous server, stops the new one and restores the files.
--force skips the steps; --abort stops a running upgrade. A server build that is not a signed release is rolled out
the same way by pbh apply --server-image REF. PAPERBOAT_UPGRADE_HOLD and PAPERBOAT_UPGRADE_STEPS in the settings file set the defaults.
Examples:
  pbh update --to 2026.12.20.0
  pbh update --hold 10m`,
	"update-apply": `Run the update the dashboard requested for this node, reporting each step to it. The service starts this in
its own systemd unit; run pbh update to update by hand.`,
	"status": `Show the paperboat-selfhost service state (systemctl status). A running service is not
readiness; use pbh doctor for the host and the console, Network, for what it runs.`,
	"doctor": `Check that each part on this machine runs (` + partWords + `), and on a machine
with a tunnel edge or relay that it can serve public tunnel ports: the outgoing port range, the host firewall for
the ports this node listens on (carrier, relay, claim, TCP and UDP 443) and the public port range, per-address connection limits, and a reachability test of a
test port from the control plane. Each failed check names the fix. Installations without a tunnel
need no host setup and report so. Fails when nothing is installed in --state-dir.`,
	"check-host": `Check that this operating system and architecture are supported, and with an install command's --api and
join token that this machine can use the command (as root, when it is a node already). Changes nothing.`,
	"uninstall": `Stop the service and remove its containers, host firewall rules and the pbh
executables. Protected identity,
credentials and configuration are kept for a reinstall unless --remove-data is given, which deletes them
permanently: it asks first on a terminal, and needs --yes without one. Remove the server in the console too
(Network, its region, the server), or in the admin panel (Regions). Needs root (it re-runs itself with sudo).`,
	"serve": `Run the installed node in the foreground: reapply the host firewall rules, serve the claim API on
the address chosen at install, and supervise the relay and edge containers until SIGINT or
SIGTERM. The paperboat-selfhost systemd unit runs this; run it by hand only to debug.`,
}

func isHelpFlag(arg string) bool { return arg == "--help" || arg == "-h" || arg == "-help" }

func printHelp(out io.Writer, name string, fs *flag.FlagSet) {
	fmt.Fprintf(out, "pbh %s: %s\n\nFlags:\n", name, commandHelp[name])
	fs.SetOutput(out)
	fs.PrintDefaults()
}
