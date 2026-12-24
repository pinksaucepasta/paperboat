## pb whois

Show who is connecting to an app on this machine

### Synopsis

Show who is connecting to an app on this machine over private access. Give the address your app
sees the connection come from, such as 127.0.0.1:52144, while the connection is open. The answer
is the person's email, name and user ID, or the name of the API token or recipe that connects.

It answers for the account Paperboat runs as on this machine and for root, and only for
connections that are open now. Use --udp for a UDP app. An HTTP app does not need this command:
it gets the same facts in the Paperboat-User-* headers of every request.

JSON output is supported with --json.

```
pb whois <address:port> [flags]
```

### Examples

```
  pb whois 127.0.0.1:52144
  pb whois 127.0.0.1:52144 --json
  pb whois 127.0.0.1:52144 --udp
```

### Options

```
  -h, --help   help for whois
      --json   print JSON
      --udp    the app uses UDP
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

