# Sharing and reaching apps

## Which one

| The person wants | Use |
|---|---|
| A quick link to an app that runs now | a temporary tunnel |
| A link that stays, also after a restart | a lasting tunnel |
| A link to files or folders, not an app | `pb share` |
| To use a machine's port or a device near it from their own machines | a service |
| A database or port from this computer only, for now | private access |

## Temporary tunnels

A temporary tunnel serves a port of the computer that `pb tunnel` runs on.

```sh
pb tunnel 3000 --private --ttl 8h --background --json
pb tunnel list --json
pb tunnel delete tunnel_abc123
```

- `--background` returns when the link is ready. Without it the command runs until it is stopped.
- `--ttl 2h` ends the link by itself; the most is 24h. The link shows the app as it is now, so a change needs no new one.
- Start the app so that it runs on after your command ends, or the link shows "App not responding".
- The person opens a private link in any browser, also on their phone, signed in to the same Paperboat account.
- For an app on another machine, run it there: `pb exec homelab -- pb tunnel 3000 --private --ttl 8h --background --json`.
- If a dev server refuses the public host name, add `--host-header localhost`.
- `pb tunnel make-permanent tunnel_abc123 --name web` keeps the same link for good.

## Files

```sh
pb share report.pdf --private --ttl 8h --json
pb share report.pdf data.csv ./photos --on homelab --private --json
```

- It is one link to everything you name. It shows a copy: after a change, share again. Pages open without their scripts; for those use a tunnel.
- Without `--on` this computer serves the link and has to stay on.
- `pb tunnel delete tunnel_abc123` stops it, as for every link.

## Tunnels

```sh
pb tunnel create web 8080 --private --wait --json
pb tunnel status web --json
pb tunnel list --json
```

Deleting ends the link for everyone. Only after the person said yes:

```sh
pb tunnel delete web --yes
```

## Who can open a link

`--private` is only the person. Ask before every one of these:

```sh
pb tunnel access tunnel_abc123 private --allow ana@example.com
pb tunnel access web team
pb tunnel access web public
```

`public` means anyone who has the link. Say that in the question. `private`, `team` and `public` each end the access of
everyone on the tunnel's list of people; to add one person and keep the others, use `--allow` alone.
Without a new choice these commands only show who can open it, which is always fine: `pb tunnel access web --json`.

## Services

A service gives a machine's port, or a device on its network, an address that works on the person's other machines.
Without an access rule only the person can reach a new one, but a rule that is there already may let others in, so ask
before you publish.

```sh
pb service ls --json
pb service publish homelab 3000 --name app
pb discover homelab --json
pb service publish homelab 192.168.1.20 --name nas --ports 22,443
pb service publish homelab 8000 --name dashboard --on nas
pb service unpublish app.homelab
```

The app is `app.homelab.<domain>`; the device is `nas.<domain>`, or `nas.homelab.<domain>` with `--scope machine` and
for people who are not admins of the team. With `--on` the port is an app's on a published device, and opens as
`dashboard.nas.<domain>` in a browser only. The answer of `pb service publish` has the name in `fqdn`.

Letting others in is an access rule in the team's policy. That is the person's decision, made in the console or with
`pb policy set`.

## Private access

```sh
pb access machine db --port 5432 --listen 127.0.0.1:5432
```

This runs until you stop it, so start it in the background and end it when you are done. Without `--listen` it picks a
free port and prints it. Never listen on `0.0.0.0`
without asking: that opens the port to the whole network.
