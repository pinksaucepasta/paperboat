## pb exit use

Send browser traffic through a machine

### Synopsis

Send web browsing and apps that use the system proxy on this computer through <machine>. The machine
must be offered as an exit node and the policy must allow you the action exit_node on it.
Addresses on your own network, private ranges and Paperboat's own names never go through
it. The choice is kept for this OS user until pb exit off or pb auth logout; the local proxy
picks it up within a few seconds. A proxy setting you or your company already made is left in
place, and web browsing then does not go through the machine.

JSON output is supported with --json.

```
pb exit use <machine> [flags]
```

### Examples

```
  pb exit use homelab
```

### Options

```
  -h, --help   help for use
      --json   print JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb exit](pb_exit.md)	 - Send browser traffic through one of your machines

