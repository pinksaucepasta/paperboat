package main

var filesHelpTexts = map[string]helpText{
	"pb inbox": {
		Long: `Manage this machine's Paperboat Inbox, where files sent to it arrive. Three settings and one
queue live here: the local directory received files are written to (path, set, reset), the
account's rule for team file requests (policy), and the team file requests waiting for your
decision (requests, approve, decline). Files stay in the Inbox until you remove them. Sending
is pb send.`,
		Example: `
  pb inbox path
  pb inbox requests
  pb inbox policy automatic`},
	"pb inbox path": {
		Long: `Print the directory on this machine where received files are written. It is a setting of
this machine only and has nothing to do with where your own sends go.`,
		Example: `
  pb inbox path
  pb inbox path --json`},
	"pb inbox set": {
		Long: `Set the directory received files are written to. Give a full path on this computer, written
the way this computer writes paths; ~ at the start means your home directory. A relative path is
refused. The directory is created if it does not exist and must be writable only by you.
Files already delivered stay where they are.`,
		Example: `
  pb inbox set ~/Inbox
  pb inbox set /srv/incoming --json`},
	"pb inbox reset": {
		Long: `Restore the default receiving directory for future files: Paperboat in your Downloads folder,
~/Paperboat/Inbox on a Mac. Files already delivered stay where they are, and the account's
team request policy is unchanged. Use pb inbox set to choose another directory.`,
		Example: `
  pb inbox reset`},
	"pb inbox requests": {
		Long: `List team file requests, one per line: request ID, sender account, number of files,
status and expiry. A request is a sender asking to deliver an exact set of files; approve or
decline it by its request ID. Filter with --owner, --q and --state; the list stops at --limit
unless you pass --all.`,
		Example: `
  pb inbox requests
  pb inbox requests --state pending --json`},
	"pb inbox approve": {
		Long: `Approve one pending team file request. The sender can then deliver exactly the files in the
request, no others. File names are checked against this computer's rules first, and a request
this system cannot store is refused before it is approved.

--generation is optional: without it the command uses the request's current generation. Pass it
to approve only if the request has not changed since you looked at it.`,
		Example: `
  pb inbox requests
  pb inbox approve request_abc123`},
	"pb inbox decline": {
		Long: `Decline one pending team file request. The sender is told it was declined and cannot
deliver those files. --generation is optional: without it the command uses the request's
current generation.`,
		Example: `
  pb inbox decline request_abc123
  pb inbox decline request_abc123 --json`},
	"pb inbox policy": {
		Long: `Show or set how team file requests are accepted. With no argument it prints the current
setting. manual means you approve each request yourself; automatic accepts them. The setting is
account-wide, not per machine.

Setting the policy also sets the receipt email to match --receipt-email: pass it to send
receipt email, leave it out to turn receipt email off.`,
		Example: `
  pb inbox policy
  pb inbox policy automatic
  pb inbox policy manual --receipt-email`},
	"pb share": {
		Long: `Make one web link to files and folders. Whoever has the link opens it in a browser, without
Paperboat. A page, picture, PDF or text opens there and other files download; a folder, or several
files (at most 100 in one link), shows as a list. A page runs no scripts. To share an app or a website, share its port with pb tunnel.

The files are copied into this computer's Paperboat Inbox, which serves the link, so this computer has
to stay on. With --on the files go to that machine of yours first and it serves the link, also while
this computer is off. The link shows the copy: later changes to your files are not in it.

It is public unless your workspace's policy sets another default (default_access). On the Free plan a
public link is open only to you and the people you add, who sign in. --public, --private (only you)
and --team (teammates you grant) choose for this one, and --allow adds people by email. The link ends
after 24 hours, or sooner with --ttl. Plan limits apply only on a server with plans.

A link is a tunnel: pb tunnel list shows yours, pb tunnel delete stops one, and pb tunnel access
changes who can open it. The files stay in the Inbox when the link ends.`,
		Example: `
  pb share report.pdf
  pb share ./photos --on homelab
  pb share report.pdf --allow ana@example.com --ttl 2h
  pb share report.pdf data.csv ./photos --private --json
  pb tunnel list
  pb tunnel delete tunnel_abc123`},
	"pb send": {
		Long: `Send files or folders to a machine's Paperboat Inbox. Name the machine with --to. Without
--to the command uses the saved default (pb send destination set) or, inside a terminal
session, that session's destination. When neither is set, a terminal asks which machine; a script
must name it. In a terminal, pb send without a path opens a file picker.

A link named on the command line sends what it points to. A folder arrives as a folder of the
same name; links and special files inside it are not sent and are counted as skipped. A name
the receiving OS cannot store is sent under a safe form (CON.txt becomes _CON.txt), one line
each. The destination must be enrolled, not revoked, and the policy must allow you
files on it (pb policy explain). Sending to this computer copies into its own Inbox.

Repeat --to to send to several machines. tag:<name> stands for every machine of the workspace with
that tag, tag:<name>+<name> for the machines that have all of these tags, and all for every machine
of the workspace; machines that take no files from you, app machines and this computer are left out of
them. Each machine gets the files once, however often it is named, as an ordinary send of its own:
one that fails does not stop the others, each gets one line, and the command exits with an error
when any failed. --json then lists every machine. In a terminal, more than 10 machines are only sent
to after you confirm, or with --yes. A machine that is itself named "all" is reached by its ID.

Your app machines receive files too, by name or ID, from any machine of yours. An app machine whose app is
closed gets them when Paperboat is opened on it; the sending machine must be online then.

Files for a computer that is offline, or whose Paperboat is starting, wait on this machine for up
to 7 days, encrypted so that only that computer can open them, and arrive when it takes files again;
this machine must be online and signed in to pb then. --hold-on names another machine to keep them. A team's policy file says
which machines may (hold_files). pb send list shows what waits; pb send cancel takes it back.

In a team that connected storage (pb team bucket), files for a teammate wait there encrypted instead,
for up to 30 days, when their machine is offline or they have to approve them first; the command ends
once the files are stored. Files that need no approval go straight to a machine that is online.

Sends between your own machines need no approval. On a team that approves incoming files, the
command waits for the recipient's decision (--no-wait asks and exits) and exits with an error
if it is declined. The command succeeds only once the receiver has verified
and recorded the files. --unlimited lifts the size limit by sending only directly between the
two machines or through your own relay, and waits while neither is available; without it your
account's transfer mode applies. A self-hosted server has no size limit.`,
		Example: `
  pb send
  pb send report.pdf --to db
  pb send ./dist --to laptop
  pb send app.tar --to tag:ci --to tag:web --to laptop
  pb send app.tar --to tag:ci+web
  pb send notes.txt --to all
  pb send notes.txt
  pb send report.pdf --to laptop --hold-on homelab
  pb send big.iso --to db --unlimited`},
	"pb send destination": {
		Long: `Show the saved default machine for pb send, or with --session the destination saved for one
terminal session. --to on a single send overrides it. This setting only chooses where your
sends go; it does not change any Inbox directory.`,
		Example: `
  pb send destination
  pb send destination --session S123 --json`},
	"pb send destination set": {
		Long: `Save a machine, by name or ID, as the default destination for pb send: account-wide, or for
one terminal session with --session. The machine is looked up first, so a wrong name is refused.`,
		Example: `
  pb send destination set laptop
  pb send destination set laptop --session S123`},
	"pb send destination clear": {
		Long: `Clear the saved default send destination, account-wide or for one --session. Transfers
already made and files already received are unaffected; later sends need --to again.`,
		Example: `
  pb send destination clear`},
	"pb send list": {
		Long: `List your sends that wait for an offline machine, an approval or an app machine that has not collected them, where they are kept and what
they wait for. With --on, list the outgoing transfers to that machine instead. Filter those with --q (file name or transfer ID), --state and --session; page
with --limit (default 50) and --offset. Use a listed transfer ID with status or cancel. For
sends to this computer the history is read from the local Inbox.`,
		Example: `
  pb send list
  pb send list --on laptop
  pb send list --on laptop --state failed --json`},
	"pb send status": {
		Long: `Show what a waiting send, named by its ID in pb send list, waits for. With --on, the machine the files
were sent to, show one outgoing transfer: its delivery progress and receipt. Delivered to the receiver is not the same as verified by it;
only the receiver's verified receipt means done.`,
		Example: `
  pb send status request_abc
  pb send status transfer_abc --on laptop
  pb send status transfer_abc --on laptop --json`},
	"pb send cancel": {
		Long: `Take back a waiting send by its ID in pb send list: the kept copy is deleted. With --on, the machine the
files were sent to, cancel one outgoing transfer batch by its transfer ID. The command prints the batch's resulting state; files that were already
delivered are not deleted.`,
		Example: `
  pb send cancel request_abc
  pb send cancel transfer_abc --on laptop`},
	"pb recordings": {
		Long: `List, replay and export terminal recordings, and start or stop recording a session you are
attached to. Team recordings are made on the recorded machine and stay there, encrypted for the
team; the team's bucket can hold an archived copy. Replay and export are audited by Paperboat
before any data moves, come encrypted from the bucket, or from the machine when the bucket does
not hold the whole recording, and are decrypted on your computer with your unlocked ENV vault (pb env unlock).

The policy action record covers Paperboat terminals and pb exec, not ssh, scp, sftp or rsync. On a server without plans, a finished recording is copied to the server's own storage by itself,
when that storage is set up, and it plays from there first.`,
		Example: `
  pb recordings list
  pb recordings play rec_abc123 --speed 2
  pb recordings export rec_abc123 -o session.cast
  pb recordings share rec_abc123 --allow ana@example.com`},
	"pb recordings list": {
		Long: `List recordings you may replay, one per line: ID, machine, start time, length (or
"recording" while it runs), kind (terminal or exec), trigger and state (with "shared" while a link
opens it), then what it is called and
what ran in it (a command line, or a terminal's title); a pb exec recording also shows the OS user
and the exit code. Names and command lines are sealed to the recording key: they show when your ENV
vault is unlocked and holds that key, else "(locked)" (--json adds them as "name" and "command").
Team admins see all of a team's recordings;
other members see the ones they may replay. --team defaults to the active workspace (in
Personal, your own); --machine limits the list to one machine ID. Deleted recordings are left out;
--deleted lists them instead. The list stops at --limit unless you pass --all.`,
		Example: `
  pb recordings list
  pb recordings list --team acme --machine m_abc123
  pb recordings list --json`},
	"pb recordings play": {
		Long: `Replay one recording in this terminal at its recorded pace. --speed scales the pace and
--idle-limit caps any pause between frames (default 2s); both must be positive. The replay
is audited and needs your ENV vault unlocked; if it is locked the command says to run
pb env unlock. A whole copy in the bucket is played first, else the
machine's. --archive plays what the bucket holds of a recording that is not all there, for when
the machine is offline.

On a server without plans the bucket is the server's own storage.`,
		Example: `
  pb recordings play rec_abc123
  pb recordings play rec_abc123 --speed 2 --idle-limit 1s
  pb recordings play rec_abc123 --archive`},
	"pb recordings export": {
		Long: `Write one recording as an asciicast v2 file that standard players read. -o names the file;
without it the recording goes to standard output. The file is created readable by you only and
an existing file is never overwritten; a partial file is removed if the export fails. Like a
replay, the export is audited and needs your unlocked ENV vault. A whole copy
in the bucket is read first, else the machine's. --archive reads what the bucket holds of a
recording that is not all there, for when the machine is offline.

On a server without plans the bucket is the server's own storage.`,
		Example: `
  pb recordings export rec_abc123 -o session.cast
  pb recordings export rec_abc123 --archive > session.cast`},
	"pb recordings share": {
		Long: `Share one finished recording by link. --allow lets the people you name open it after they sign in
with that email address; --team lets the members of the recording's team open it after they sign in;
--public lets anyone who has the link open it. The workspace's plan and policy (recording_sharing)
may refuse some of these. The link works for 7 days unless --ttl says otherwise. Plan limits apply only on a server with plans.

Without --public, --team, --allow, --remove or --ttl the command prints the link a shared recording already
has. With them it changes who can open that link and until when: --allow and --remove add to and
take from the list, and the link stays the same.

The link opens this recording and nothing else of your account. The part after the # is its key:
it is made on your computer with your unlocked ENV vault (pb env unlock) and Paperboat never sees
it, so send the whole link. Viewers see everything shown in the recording and can keep a copy.`,
		Example: `
  pb recordings share rec_abc123 --allow ana@example.com
  pb recordings share rec_abc123 --public --ttl 24h
  pb recordings share rec_abc123`},
	"pb recordings share stop": {
		Long: `Stop sharing a recording. Its link stops opening at once, also for whoever is loading it now;
sharing it again makes a new link. The recording itself stays, and people who already watched it
may have kept a copy.`,
		Example: `
  pb recordings share stop rec_abc123`},
	"pb recordings start": {
		Long: `Start recording the terminal session that a pb connect on this computer is attached to.
Everyone attached sees a REC mark while it records. The session ID is optional; name it when
you are attached to more than one session.

You record your own machines on every plan; a team's machines need the Teams plan, and the team
may let only its admins start. The first recording sets up its encryption key, and asks for a
environment password if you have none. A refusal says why and what to do.`,
		Example: `
  pb recordings start
  pb recordings start S123 --json`},
	"pb recordings stop": {
		Long: `Stop recording the terminal session that a pb connect on this computer is attached to. The
session ID is optional; name it when you are attached to more than one session. A recording a
rule started can only be stopped by an admin.`,
		Example: `
  pb recordings stop
  pb recordings stop S123 --json`},
}
