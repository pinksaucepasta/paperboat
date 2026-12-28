package main

var machineHelpTexts = map[string]helpText{
	"pb machine": {
		Long: `List and manage the machines enrolled in your account: print the command that enrolls a new
one (add), rename it, choose whether it may sleep (availability), tag it, or revoke it. To turn
a service off on a machine, deny it in the policy (a rule {"src": ["*"], "dst": ["machine:NAME"], "deny": [...]} saved with pb policy set). These commands name any enrolled machine by name
or ID; pb setup is what configures the machine you are sitting at. Revoking disconnects the
enrollment, it does not just hide the machine from the list.

In an interactive terminal, pb machine with no subcommand opens the machine picker. Elsewhere it
prints this help.`,
		Example: `
  pb machine list
  pb machine add --name db-1
  pb machine revoke old-laptop`},
	"pb machine list": {
		Long: `List your machines and app machines, online ones first, one per line: name,
state, when it was last seen and its system. Owner, tags and what you may do show when they differ between
machines; --wide always shows them, with the IDs. Filter with --tag (repeat it to require several tags),
--owner, --q and --state. The list stops at --limit unless you pass --all, and says how many
more exist.

With --json the output is {"version", "machines", "total"}.`,
		Example: `
  pb machine list
  pb machine list --tag prod --tag ci
  pb machine list --state offline --json`},
	"pb ls": {
		Long: `The same as pb machine list. List your machines and app machines, online ones first, one per line: name,
state, when it was last seen and its system. Owner, tags and what you may do show when they differ between
machines; --wide always shows them, with the IDs. Filter with --tag (repeat it to require several tags),
--owner, --q and --state. The list stops at --limit unless you pass --all, and says how many
more exist.

With --json the output is {"version", "machines", "total"}.`,
		Example: `
  pb ls
  pb ls --tag prod --tag ci
  pb ls --state offline --json`},
	"pb machine add": {
		Long: `Print the one-shot commands that enroll a new machine: one for Linux and macOS, one for
Windows. Run the printed command on the new machine soon after: the enrollment token in it is
single-use and expires (--json shows expires_at). With --workspace the token
is for that workspace. --name suggests the machine's hostname.

In a terminal pb then waits and says when the machine joined; Ctrl+C stops waiting and the
printed command stays valid. In a script (or with --json) it prints the commands and ends.

If the printed commands cannot be shown, the unused enrollment is cancelled again.`,
		Example: `
  pb machine add
  pb machine add --name db-1
  pb machine add --workspace acme --json`},
	"pb machine rename": {
		Long: `Rename a machine, selected by its current name or ID. Any name works: like Tailscale it is
lowercased, accents are dropped and other characters become hyphens ("Zoë's Mac" becomes
zoes-mac); the assigned name is printed. An app machine keeps its name as typed. Its ID and grants
stay as they are. Afterwards the local machine list refreshes, so the new name resolves at once.`,
		Example: `
  pb machine rename old-name db-1
  pb machine rename m_abc123 db-1 --json`},
	"pb machine revoke": {
		Long: `Disconnect a machine and revoke its enrollment: its credentials lose authority and it
leaves your list. Revoking is not undone; the machine has to be enrolled again.

In a terminal pb asks you to type the machine's name. Pass --yes in scripts; without a terminal
the command needs --yes.

Revoking an app machine signs its Paperboat app out and drops the files waiting for it.

Revoking a machine that is already disconnected reports success. If the machine was lost or
compromised, rotate your ENV keys afterwards.`,
		Example: `
  pb machine revoke old-laptop
  pb machine revoke old-laptop --yes --json`},
	"pb machine availability": {
		Long: `Choose whether a machine may sleep. --mode allow-sleep lets it sleep when idle; --mode
keep-awake keeps it available while idle, which can raise battery use and heat and keep a laptop
awake with the lid closed, so pb prints a one-line note when you choose it.


The setting is saved first. The command then waits up to 5 seconds for the machine to report
that it applied it and says either "applied" or "saved; application is pending" (for example
while the machine is offline).`,
		Example: `
  pb machine availability db --mode keep-awake
  pb machine availability db --mode allow-sleep`},
	"pb access": {
		Long: `Open private access to something that is never published: a service on one of your
enrolled machines (machine) or an existing private tunnel route (tunnel). Each command opens a
listener on a loopback address of this computer and runs in the foreground; Ctrl-C closes it
and the access ends with it. Nothing here makes a public URL; public access is pb tunnel.
Access is authorized for the exact machine, port or route, and team machines also
need the matching grant.`,
		Example: `
  pb access machine db --port 5432
  pb access tunnel myroute --listen 127.0.0.1:8080`},
	"pb access machine": {
		Long: `Forward a loopback address on this computer to one TCP port of an enrolled machine, for
example a database that only listens on that machine. The command runs in the foreground, prints
the address it listens on, and stops on Ctrl-C (exit status 130). Only this computer can reach
the listener, up to 128 connections at once.

--port is required. --listen is an IP address with an optional port; the default 127.0.0.1:0
picks a free loopback port. 0.0.0.0 or a LAN address opens it to your network (with a warning). The target machine must offer the
service and its connection must be authorized. For a team machine that includes a grant of
private_access.`,
		Example: `
  pb access machine db --port 5432
  pb access machine db --port 6379 --listen 127.0.0.1:6379
  pb access machine db --port 5432 --json`},
	"pb access tunnel": {
		Long: `Open private TCP access to an existing private tunnel route, selected by tunnel or route ID.
The command opens a loopback listener on this computer, prints its address and keeps the access
alive with periodic heartbeats; the access is released when the command ends or stops
heartbeating.

--listen is an IP address with an optional port; the default 127.0.0.1:0 picks a free
loopback port. 0.0.0.0 or a LAN address opens it to your network (with a warning).`,
		Example: `
  pb access tunnel myroute
  pb access tunnel tun_abc123 --listen 127.0.0.1:8080`},
	"pb relay": {
		Long: `Inspect the relays this computer can use. A relay carries traffic between machines when
they cannot reach each other directly. The list follows your account's relay choice:
Paperboat's relays and your own, only your own, or only Paperboat's, and shows how long
this machine took to reach each one.`,
		Example: `
  pb relay list
  pb relay list --json`},
	"pb relay list": {
		Long: `List the relays this computer can use: Paperboat's relay regions from the signed network
authority and your own relays. Paperboat's relays are shown once per region; your own
relays are listed by name. In mixed mode both appear. In self-hosted-only mode only your
own relays appear, including unavailable ones, and Paperboat's regions are never used
instead. In managed-only mode only Paperboat's relay regions appear.

STATUS is reported_ready when the control plane lists a relay of the region ready and either
its signed observation is under 15 seconds old or this machine reached it within the last
5 minutes; it is not a live connection test. LATENCY is the best connect time this
machine last measured to the region's relays, as its daemon reported it (measured about every
15 minutes, shown while under an hour old). It is "-" until a measurement exists. The numbers
are for display and never choose a path.

Sign-in and the local daemon are required. With --json the output is paperboat.relay-list/v1:
the pool mode and the relays, each with latency_ms once measured.`,
		Example: `
  pb relay list
  pb relay list --json`},
	"pb edge": {
		Long: `Inspect the regions that serve the active workspace's tunnels: Paperboat's
regions, or the regions of the self-hosted servers you selected. Listing a region never grants
a route admission.`,
		Example: `
  pb edge list
  pb edge list --workspace acme --json`},
}
