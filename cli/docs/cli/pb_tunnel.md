## pb tunnel

Share a port on an address that stays the same

### Synopsis

Manage tunnels. A tunnel keeps its address, routes, domains and access rules across sessions and restarts; manage it with create, list,
show, route, domain, policy, pause, resume and delete. In a terminal, pb tunnel
with no subcommand opens the share screen: the apps on this computer and every link.

For a link that ends by itself use pb preview; pb preview make-permanent turns it into a tunnel
at the same address.

With --json, this command group lists its available commands.

```
pb tunnel [flags]
```

### Examples

```
  pb tunnel create web 8080
  pb tunnel list
  pb tunnel status web
```

### Options

```
  -h, --help   help for tunnel
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --json               print machine-readable JSON
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files
* [pb tunnel access](pb_tunnel_access.md)	 - Show or change who can open this tunnel
* [pb tunnel address](pb_tunnel_address.md)	 - Change a tunnel's public address
* [pb tunnel create](pb_tunnel_create.md)	 - Create a tunnel
* [pb tunnel delete](pb_tunnel_delete.md)	 - Delete endpoints and routes while preserving user DNS records
* [pb tunnel doctor](pb_tunnel_doctor.md)	 - Diagnose tunnel health
* [pb tunnel domain](pb_tunnel_domain.md)	 - Serve a tunnel at hostnames under your workspace's domains
* [pb tunnel extend](pb_tunnel_extend.md)	 - Move a tunnel's time limit to now plus --ttl
* [pb tunnel inspect](pb_tunnel_inspect.md)	 - Show daemon-local HTTP captures
* [pb tunnel ip-rules](pb_tunnel_ip-rules.md)	 - Show or set which client addresses may open this tunnel
* [pb tunnel key](pb_tunnel_key.md)	 - Manage access keys, for scripts and webhooks that can't sign in
* [pb tunnel list](pb_tunnel_list.md)	 - List tunnels
* [pb tunnel logs](pb_tunnel_logs.md)	 - Show tunnel logs
* [pb tunnel pause](pb_tunnel_pause.md)	 - Pause new traffic while preserving tunnel identity and configuration
* [pb tunnel policy](pb_tunnel_policy.md)	 - Manage permission to activate a private port on demand
* [pb tunnel rename](pb_tunnel_rename.md)	 - Rename a tunnel
* [pb tunnel replay](pb_tunnel_replay.md)	 - Send one captured HTTP request again, as it was or edited
* [pb tunnel resume](pb_tunnel_resume.md)	 - Resume new traffic for a preserved tunnel
* [pb tunnel route](pb_tunnel_route.md)	 - Manage tunnel routes
* [pb tunnel show](pb_tunnel_show.md)	 - Show a tunnel
* [pb tunnel status](pb_tunnel_status.md)	 - Show tunnel health

