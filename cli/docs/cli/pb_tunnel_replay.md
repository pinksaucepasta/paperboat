## pb tunnel replay

Send one captured HTTP request again, as it was or edited

### Synopsis

Send one captured HTTP request again to the same tunnel origin. This repeats whatever the
request did, including side effects such as payments or writes. Name the capture by its ID
(from pb tunnel inspect) and pass --route when the tunnel has several routes. An idempotency
key is generated unless you pass --idempotency-key; reuse one key to retry safely.

--request, --path, --header and --data change the request first; the rest is sent as captured.
It always goes to the same service.

JSON output is supported with --json.

```
pb tunnel replay <tunnel> <capture-id> [flags]
```

### Examples

```
  pb tunnel replay web cap_123
  pb tunnel replay web cap_123 --header "X-Debug: 1" --data @body.json
  pb tunnel replay web cap_123 --route route_xyz --idempotency-key order-42
```

### Options

```
  -d, --data string              send another body, or the content of a file with @file
  -H, --header stringArray       set a header as "Name: value", or remove it with "Name:" (repeatable)
  -h, --help                     help for replay
      --idempotency-key string   explicit idempotency key for safe retry (generated when omitted)
      --json                     print canonical JSON
      --path string              send it to another path of the same service, with its query
  -X, --request string           send it with another method
      --route string             replay a capture from one route ID (required when the tunnel has several routes)
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --ephemeral          use the temporary preview lifecycle
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb tunnel](pb_tunnel.md)	 - Share a port on an address that stays the same

