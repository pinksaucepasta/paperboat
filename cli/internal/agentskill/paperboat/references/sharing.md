# Sharing

## Which one

| The person wants | Use |
|---|---|
| A quick link to an app that runs now | a temporary tunnel |
| A link that stays, also after a restart | a lasting tunnel |
| A link to files or folders, not an app | `pb share` |
| A service outside to send requests to an app (webhook) | a private tunnel and a key |
| An address for a database, SSH or a game server | a TCP or UDP tunnel |
| Something only their own machines should open | no link: [Reaching](reaching.md) |

## Temporary tunnels

A temporary tunnel serves a port of the computer that `pb tunnel` runs on.

```sh
pb tunnel 3000 --private --ttl 8h --background --json
pb tunnel list --json
pb tunnel delete tunnel_abc123
```

- `--background` returns when the link is ready. Without it the command runs until it is stopped.
- `--ttl 2h` ends the link by itself; the most is 24h. The link shows the app as it is now, so a change needs no new one.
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
- For somebody else add `--allow ana@example.com`, after a yes, and give the person the link to pass on.
- `pb tunnel delete tunnel_abc123` stops it, as for every link.

## Tunnels

```sh
pb tunnel create web 8080 --private --wait --json
pb tunnel status web --json
```

`pb tunnel delete web --yes` ends the link for everyone. Only after the person said yes.

## Who can open a link

`--private` is only the person. Ask before every one of these:

```sh
pb tunnel access tunnel_abc123 private --allow ana@example.com
pb tunnel access web team
pb tunnel access web public
```

`public` lets in anyone who has the link (on the Free plan only people they add, signed in). Say so when you ask. Naming
`private`, `team` or `public` removes everyone on the tunnel's list of people; `--allow` alone adds one and keeps the others.
Without a new choice these commands only show who can open it, which is always fine: `pb tunnel access web --json`.

## Webhooks

A webhook sender cannot sign in. Make a lasting private tunnel and, after a yes, a key for the sender:

```sh
pb tunnel key create web github
```

It prints the key once, with a ready webhook link. Both are secrets, so the person runs it. To see what arrives:

```sh
pb tunnel inspect web --enable --body
pb tunnel inspect web --filter path:/hooks --json
pb tunnel replay web cap_123
```

Captures hold cookies and tokens as sent: do not repeat them, and use `--disable` at the end. A replay does again what the
request did, such as a payment, so ask first.

## TCP and UDP

```sh
pb tunnel create db --tcp 5432 --private --wait --json
pb access tunnel db --listen 127.0.0.1:5432
```

The second command opens the private one on another of their machines with pb and runs until stopped. For people without pb,
such as friends in a game, it must be public: no `--private`, open to everyone, on the Pro plan or an own edge. `--udp 51820`
is always public.
`pb tunnel ip-rules db --allow 203.0.113.0/24` lets in only these addresses.

## Address

`--subdomain shop` chooses how the address starts. `--domain app.example.com` uses the person's own domain, once
`pb domain add example.com` and its DNS records are done. `pb tunnel doctor web` says where a link fails.
