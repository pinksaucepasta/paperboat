## pb recordings share

Share a recording by link, or show and change its link

### Synopsis

Share one finished recording by link. --allow lets the people you name open it after they sign in
with that email address; --team lets the members of the recording's team open it after they sign in;
--public lets anyone who has the link open it. The workspace's plan and policy (recording_sharing)
may refuse some of these. The link works for 7 days unless --ttl says otherwise. Plan limits apply only on a server with plans.

Without --public, --team, --allow, --remove or --ttl the command prints the link a shared recording already
has. With them it changes who can open that link and until when: --allow and --remove add to and
take from the list, and the link stays the same.

The link opens this recording and nothing else of your account. The part after the # is its key:
it is made on your computer with your unlocked ENV vault (pb env unlock) and Paperboat never sees
it, so send the whole link. Viewers see everything shown in the recording and can keep a copy.

JSON output is supported with --json.

```
pb recordings share <recording-id> [flags]
```

### Examples

```
  pb recordings share rec_abc123 --allow ana@example.test
  pb recordings share rec_abc123 --public --ttl 24h
  pb recordings share rec_abc123
```

### Options

```
      --public           let anyone with the link open it
      --team             let the members of the recording's team open it, after signing in
      --allow strings    let these people open it, after signing in: email addresses or *@domain (comma-separated or repeatable)
      --remove strings   take these people off the list (comma-separated or repeatable)
      --ttl duration     how long the link works, such as 24h; 0 for until you stop it (default 168h0m0s)
      --json             print JSON
  -h, --help             help for share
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
* [pb recordings share stop](pb_recordings_share_stop.md)	 - Stop sharing a recording

