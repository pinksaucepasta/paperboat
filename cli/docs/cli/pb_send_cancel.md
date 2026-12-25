## pb send cancel

Take back a waiting send, or with --on cancel a file transfer batch

### Synopsis

Take back a waiting send by its ID in pb send list: the kept copy is deleted. With --on, the machine the
files were sent to, cancel one outgoing transfer batch by its transfer ID. The command prints the batch's resulting state; files that were already
delivered are not deleted.

JSON output is supported with --json.

```
pb send cancel <id> [flags]
```

### Examples

```
  pb send cancel request_abc
  pb send cancel transfer_abc --on laptop
```

### Options

```
  -h, --help             help for cancel
      --json             print JSON
      --on string        machine the files were sent to, by name or ID; without it, sends that wait for an offline machine or an approval
      --session string   terminal session ID for destination context
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb send](pb_send.md)	 - Send files or folders to a machine's Paperboat Inbox

