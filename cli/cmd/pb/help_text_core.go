package main

var coreHelpTexts = map[string]helpText{
	"pb config set": {
		Long: `Set one local configuration key of this CLI installation. The keys are server (the
Paperboat server URL: absolute http or https, without credentials, query or fragment),
ssh-target-port (1-65535, the port registered for this machine's managed SSH target),
agent-skill (on or off; on by default) and telemetry (on, off or default; on in release builds). Telemetry sends crash reports and anonymous
failure counts (fixed failure codes per release and OS; never your email, machine names, paths,
addresses or content) so failures are fixed without you reporting them. With a server of your own the crash
reports go to that server, and nothing goes to Paperboat. Off sends nothing, for this
CLI and the running daemon at once, without a restart (its other service processes within 30 s; they
drop what they had queued, and turning it back on resumes); local logs keep working and support is best-effort.
PB_TELEMETRY=0 (or the older PB_SENTRY_ENABLED=false) does the same for one process; the
environment wins over the config (PB_TELEMETRY first). route names the server route requests take (default).
pb status and pb doctor show the current choice. Check the effective value afterwards with pb config show; pb config unset
<key> puts any of these back to its default.

pb keeps a skill for AI agents (Claude Code, Codex, Cursor and others) in ~/.agents/skills/paperboat, and in
the folders of Claude Code, Antigravity and Kiro when they are used here. It teaches them to use pb and gives them no
access of its own. agent-skill off removes it and keeps it away. A copy you changed is yours: pb neither updates nor removes it.`,
		Example: `
  pb config set server https://api.example.test
  pb config set ssh-target-port 2222
  pb config set telemetry off
  pb config set agent-skill off
  pb config set server https://api.example.test --json`},
	"pb config unset": {Example: `
  pb config unset route
  pb config unset telemetry --json`},
	"pb config sync": {Example: `
  pb config sync path
  pb config sync validate
  pb config sync apply`},
	"pb config sync validate": {Example: `
  pb config sync validate
  pb config sync validate --repository config-repo --json`},
	"pb config sync apply": {Example: `
  pb config sync apply
  pb config sync apply --yes`},
	"pb session rename": {Example: `
  pb session rename Studio sess-1234 demo`},
	"pb session close": {Example: `
  pb session close Studio sess-1234
  pb session close Studio --all
  pb session close Studio --all --yes`},
	"pb session delete": {Example: `
  pb session delete Studio sess-1234
  pb session delete Studio --all --yes`},
	"pb new": {Example: `
  pb new
  pb new --name demo
  pb new --record`},
	"pb setup": {
		Long: `Enroll this machine in the signed-in account and set it up: create its Inbox, install the
running executable as the Paperboat service, and register its managed SSH target. To add a
computer, use pb login; setup runs the same steps again to repair one, and signs you in first
when you are signed out. --name chooses the machine name (the policy decides who may use what on it), and
--ssh-port names the loopback port of the SSH server already running here (default 22).

On Windows, setup prepares OpenSSH first and may ask for administrator approval. On macOS a
hostname such as Name.local is shortened to its first label for the machine name.`,
		Example: `
  pb setup --name studio
  pb setup --name studio --ssh-port 2222
  pb setup --name studio --json`},
	"pb install": {Example: `
  pb install
  pb install --json`},
	"pb uninstall": {Example: `
  pb uninstall
  pb uninstall --yes`},
	"pb reset": {Example: `
  pb reset
  pb reset --yes --enrollment-token-file "$HOME/pb-token"`},
	"pb doctor": {
		Long: `Check this computer, or this computer and one machine you name.

pb doctor only looks: it never starts, restarts or changes anything. --repair
performs the supported local fixes first, then checks: it repairs the installed
host service when it is not serving (this asks for administrator approval; on
Windows a paired computer is always repaired) and starts the background service
if it is not running.

Problems are listed first, each with the one thing to do about it. -v lists
every check. Marks: ✓ ok, ! warning, ✗ failed, ? not checked, … in progress.

Exit status:
  0  healthy: nothing for you to do (a check that could not be run, or an
     update or service start still finishing, is not a problem)
  1  a problem was found (a warning or a failure)
  2  pb doctor could not run, or the arguments are wrong

--json prints one paperboat.doctor/v1 report; needs_action is true when the exit
status is 1.`,
		Example: `
  pb doctor
  pb doctor -v
  pb doctor studio --json
  pb doctor --repair`},
	"pb bugreport": {
		Long: `Collect a bounded, redacted diagnostic bundle for support. The bundle holds a manifest,
recent events, redacted events and status. Plain pb bugreport uploads it
and prints the support reference, who to give it to, and the categories and bytes it sent. The
server deletes an uploaded bundle after 14 days. --record
starts recording, you reproduce the issue and press Enter, then it uploads; while recording, this
computer traces every operation, tagged with the reference. --local keeps the bundle on this
computer only: nothing is sent or traced, and the command prints where the bundle is.`,
		Example: `
  pb bugreport
  pb bugreport --record
  pb bugreport --local
  pb bugreport --json`},
	"pb status": {
		Long: `Show this machine's Paperboat state, or the observed status of the machine you name. It is
a snapshot, not a wait: use pb doctor for a deeper check, pb daemon status for the background
service and pb wait to wait for a condition. On a machine that is waiting to be added, status
reports the signed-out state; run pb login.`,
		Example: `
  pb status
  pb status studio
  pb status --json`},
	"pb wait": {
		Long: `Wait until a machine satisfies a readiness condition chosen with --for. runtime waits for an
eligible runtime that is ready or degraded. transport (the default) also probes an authenticated
connection to the machine. ssh also waits for managed SSH to be ready. --timeout bounds the wait
(up to 24h); mere connectivity is never treated as readiness.

Exit status: 0 ready, 203 timed out, 205 cancelled, 1 any other failure.`,
		Example: `
  pb wait studio
  pb wait studio --for ssh --timeout 10m
  pb wait studio --json`},
	"pb ping": {
		Long: `Send authenticated health exchanges to one machine and print, per sample, the path used
(direct, regional_relay or unknown) and the round-trip time, then a loss summary.
The connection is set up before the first sample and is not part of any round-trip time.
--count sets the number of samples (1-100, default 4) and --timeout bounds each (default 10s,
at most 1m). Exit status is 1 when every sample is lost. An offline machine is an error, not a
lost sample. A reachable transport does not mean the service on the machine is ready.`,
		Example: `
  pb ping studio
  pb ping studio --count 10 --timeout 5s
  pb ping studio --json`},
	"pb whois": {
		Long: `Show who is connecting to an app on this machine over private access. Give the address your app
sees the connection come from, such as 127.0.0.1:52144, while the connection is open. The answer
is the person's email, name and user ID, or the name of the API token or recipe that connects.

It answers for the account Paperboat runs as on this machine and for root, and only for
connections that are open now. Use --udp for a UDP app. An HTTP app does not need this command:
it gets the same facts in the Paperboat-User-* headers of every request.`,
		Example: `
  pb whois 127.0.0.1:52144
  pb whois 127.0.0.1:52144 --json
  pb whois 127.0.0.1:52144 --udp`},
	"pb resolve": {Example: `
  pb resolve studio
  pb resolve studio --json`},
}
