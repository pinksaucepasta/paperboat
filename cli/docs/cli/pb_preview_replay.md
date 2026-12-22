## pb preview replay

Send one captured HTTP request again, as it was or edited

### Synopsis

Send one captured HTTP request again to the preview's origin, by capture ID (from
pb preview inspect). This repeats whatever the request did, including side effects. Pass
--idempotency-key when the origin supports one, to retry safely. A preview has one origin, so
unlike pb tunnel replay there is no --route.

--request, --path, --header and --data change the request first; the rest is sent as captured.
It always goes to the same service.

JSON output is supported with --json.

```
pb preview replay <preview> <capture-id> [flags]
```

### Examples

```
  pb preview replay preview_abc123 cap_456
  pb preview replay preview_abc123 cap_456 --path '/hooks?try=2'
  pb preview replay preview_abc123 cap_456 --idempotency-key order-42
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
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb preview](pb_preview.md)	 - Expose a local target through a temporary preview

