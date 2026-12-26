## pb recordings key

Manage a team's recording key

### Synopsis

Manage the team recording key that terminal recordings are sealed to. A team member who holds a copy of the current key can replace it with `pb recordings key replace`: the new key is made and signed on this computer, and machines accept it only through that signature.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb recordings key [flags]
```

### Options

```
  -h, --help   help for key
```

### SEE ALSO

* [pb recordings](pb_recordings.md)	 - List and replay terminal recordings
* [pb recordings key replace](pb_recordings_key_replace.md)	 - Replace the team's recording key with a new one signed by your copy of the current key
* [pb recordings key reset](pb_recordings_key_reset.md)	 - Replace a recording key nobody holds any more; older recordings become unreadable
* [pb recordings key status](pb_recordings_key_status.md)	 - Show the team's recording key generation, whether you hold a copy and who is waiting for one

