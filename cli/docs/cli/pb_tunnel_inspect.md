## pb tunnel inspect

Show daemon-local HTTP captures

### Synopsis

Read or manage the HTTP requests this machine's daemon captured for a tunnel. Name the
route with --route when the tunnel has several. --id shows one capture with its headers and
bodies, and --curl prints it as a curl command for this system's shell or the one in --shell; page with --cursor and --limit (1-100, default
20). --min-size and --min-request-size leave out smaller bodies. The same requests are shown live in the console, on the tunnel's Requests page.
--filter takes what that page's search field takes: text, or status:5xx, status:none, method:post, path:/hooks,
header:name=value, after:15m and before:10:30, which must all match. --har writes the matching requests to a HAR file for
other tools, without sign-in, cookie and signature headers and secrets in addresses unless --har-secrets; bodies stay as
captured. --enable and --disable turn capturing on or off, --purge deletes
the captured requests, and --body and --raw (bodies, exact requests for replay) apply only
together with --enable.

Captures are kept as sent, cookies and tokens included: whoever may inspect and replay can act as
the captured visitor on your service.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb tunnel inspect <tunnel> [flags]
```

### Examples

```
  pb tunnel inspect web --limit 10
  pb tunnel inspect web --min-size 1MB
  pb tunnel inspect web --filter "status:5xx method:post after:1h"
  pb tunnel inspect web --filter status:5xx --har failed.har
  pb tunnel inspect web --route route_xyz --id cap_123
  pb tunnel inspect web --id cap_123 --curl
  pb tunnel inspect web --enable --body
  pb tunnel inspect web --purge
```

### Options

```
      --body                      capture request/response bodies with --enable
      --curl                      print the capture named by --id as a curl command
      --cursor string             continue after a capture cursor
      --disable                   disable capture for this resource
      --enable                    enable capture for this resource
      --filter string             only matching captures: text, status:5xx, method:post, path:/hooks, header:name=value, after:15m, before:10:30
      --har string                write the matching captures, or the one named by --id, to this HAR file
      --har-secrets               leave sign-in, cookie and signature headers and secrets in addresses in the --har file
  -h, --help                      help for inspect
      --id string                 show one capture by ID, with its headers and bodies
      --json                      print canonical JSON
      --limit int                 maximum captures per request (1-100) (default 20)
      --min-request-size string   only captures whose request body is at least this big
      --min-size string           only captures whose response body is at least this big, for example 100KB or 2MB
      --purge                     purge retained captures for this resource
      --raw                       retain exact raw requests for replay with --enable
      --route string              inspect one route ID (required when the tunnel has several routes)
      --shell string              write the --curl command for bash (also zsh), powershell or cmd (default: this system's)
```

### SEE ALSO

* [pb tunnel](pb_tunnel.md)	 - Share a local app, and manage every link you made

