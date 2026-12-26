## pb tunnel logs

Show tunnel logs

### Synopsis

Show recent events of a tunnel, 1 to 200 per page (--limit, default 100; --cursor continues).
--follow waits for new entries every --interval (250ms to 1m, default 1s). Logs explain what
happened; for the current state use pb tunnel status.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb tunnel logs <tunnel> [flags]
```

### Examples

```
  pb tunnel logs web
  pb tunnel logs web --follow --interval 5s
  pb tunnel logs web --limit 50 --json
```

### Options

```
      --cursor string       continue after a log cursor
      --follow              wait for new log entries
  -h, --help                help for logs
      --interval duration   follow polling interval (250ms-1m) (default 1s)
      --json                print canonical JSON
      --limit int           maximum entries per request (1-200) (default 100)
```

### SEE ALSO

* [pb tunnel](pb_tunnel.md)	 - Share a local app, and manage every link you made

