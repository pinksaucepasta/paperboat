## pb send

Send files or folders to a machine's Paperboat Inbox

### Synopsis

Send files or folders to a machine's Paperboat Inbox. Name the machine with --to. Without
--to the command uses the saved default (pb send destination set) or, inside a terminal
session, that session's destination. When neither is set, a terminal asks which machine; a script
must name it. In a terminal, pb send without a path opens a file picker.

A link named on the command line sends what it points to. A folder arrives as a folder of the
same name; links and special files inside it are not sent and are counted as skipped. A name
the receiving OS cannot store is sent under a safe form (CON.txt becomes _CON.txt), one line
each. The destination must be enrolled, not revoked, and the policy must allow you
files on it (pb policy explain). Sending to this computer copies into its own Inbox.

Your phones receive files too, by name or ID, from any machine of yours. A phone whose app is
closed gets them when Paperboat is opened on it; the sending machine must be online then.

Files for a computer that is offline wait on this machine for up to 7 days, encrypted so that
only that computer can open them, and arrive when it is back; this machine must be online and
signed in to pb then. --hold-on names another machine to keep them. A team's policy file says
which machines may (hold_files). pb send list shows what waits; pb send cancel takes it back.

In a team that connected storage (pb team bucket), files for a teammate wait there encrypted instead,
for up to 30 days, when their machine is offline or they have to approve them first; the command ends
once the files are stored. Files that need no approval go straight to a machine that is online.

Sends between your own machines need no approval. On a team that approves incoming files, the
command waits for the recipient's decision (--no-wait asks and exits) and exits with an error
if it is declined. The command succeeds only once the receiver has verified
and recorded the files. --unlimited lifts the size limit by sending only directly between the
two machines or through your own relay, and waits while neither is available; without it your
account's transfer mode applies. A self-hosted server has no size limit.

JSON output is supported with --json.

```
pb send [path...] [--to <machine>] [flags]
```

### Examples

```
  pb send
  pb send report.pdf --to db
  pb send ./dist --to laptop
  pb send notes.txt
  pb send report.pdf --to laptop --hold-on homelab
  pb send big.iso --to db --unlimited
```

### Options

```
  -h, --help             help for send
      --hold-on string   machine that keeps the files, sealed, while the destination is offline, for at most 7 days (default: this machine; connected storage keeps them instead)
      --json             print a JSON result to stdout and progress events to stderr
      --no-wait          when the recipient approves sends by hand, ask and exit instead of waiting (nothing is sent; the request stays in their list)
      --session string   terminal session ID for destination context
      --to string        destination machine name or ID
      --unlimited        send any size, only directly or through your own relay; waits while neither is available (default: your account's transfer mode; a self-hosted server has no size limit)
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files
* [pb send cancel](pb_send_cancel.md)	 - Take back a waiting send, or with --on cancel a file transfer batch
* [pb send destination](pb_send_destination.md)	 - Show the default transfer destination
* [pb send list](pb_send_list.md)	 - List sends that wait for a machine, or with --on the file transfers to one
* [pb send status](pb_send_status.md)	 - Inspect a waiting send, or with --on a file transfer

