## pb session join

Join a shared terminal with recent output

### Synopsis

Join a terminal somebody shares with you, by its session ID or by the link you were sent. It works for a terminal shared with your team, with you, or with your email. For any other, pb asks for the join code; a script sends the code on standard input. You watch or type as its owner chose, and an email or a code opens that one terminal, never its machine.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb session join <session-id|link> [flags]
```

### Examples

```
  pb session join session_abc123
  pb session join https://console.example.com/terminal/session_abc123
```

### Options

```
  -h, --help   help for join
```

### SEE ALSO

* [pb session](pb_session.md)	 - List, reopen, share and close terminal sessions

