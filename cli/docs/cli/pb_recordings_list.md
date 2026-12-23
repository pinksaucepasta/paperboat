## pb recordings list

List the recordings you may see

### Synopsis

List recordings you may replay, one per line: ID, machine, start time, length (or
"recording" while it runs), kind (terminal or exec), trigger and state (with "shared" while a link
opens it), then what it is called and
what ran in it (a command line, or a terminal's title); a pb exec recording also shows the OS user
and the exit code. Names and command lines are sealed to the recording key: they show when your ENV
vault is unlocked and holds that key, else "(locked)" (--json adds them as "name" and "command").
Team admins see all of a team's recordings;
other members see the ones they may replay. --team defaults to the active workspace (in
Personal, your own); --machine limits the list to one machine ID. The list stops at --limit
unless you pass --all.

JSON output is supported with --json.

```
pb recordings list [flags]
```

### Examples

```
  pb recordings list
  pb recordings list --team acme --machine m_abc123
  pb recordings list --json
```

### Options

```
      --all              show every item, up to 10000
  -h, --help             help for list
      --json             print JSON
      --limit int        show at most this many items (1-200) (default 50)
      --machine string   only this machine's recordings (machine id)
      --team string      team whose recordings to list; defaults to the active workspace (personal: your own)
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb recordings](pb_recordings.md)	 - List and replay terminal recordings

