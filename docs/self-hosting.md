# Host Paperboat yourself

You run the whole of Paperboat on your own machine, under your own domain. `pbh` sets it up and looks after it.

## What you need

**A machine**: Linux with systemd on amd64 or arm64, running Ubuntu 22.04, 24.04 or 26.04, or Debian 12 or 13,
and a user that can use `sudo`. Docker Engine is installed for you when it is missing.

**A domain**, or a part of one such as `boat.example.com`, with its DNS at a company Paperboat knows (setup lists
them), and an API key from that company. The key is required: Paperboat makes every DNS record itself, and you never
make one by hand. It uses `api.`, `app.`, `admin.`, `s3.`, `*.tunnel.` and `*.runtime.` below your domain, and a
name for each node and region. It never touches a record it did not make.

**Private names** of computers are under `ppr.boats` by default; `PAPERBOAT_LOCAL_ACCESS_BASE_DOMAIN` sets another one.

**Open ports** in your provider's firewall, for a machine that runs everything:

| Protocol | Ports |
|---|---|
| TCP | 80, 443, 7272, 7274, 7277 |
| UDP | 443, 7273, 7274, 7275 |
| TCP and UDP | 10000 to 59999 (public TCP and UDP tunnels) |
| ICMP | all (recommended: for ping, and IPv6 needs it for large packets) |

## Install

```sh
curl -fsSL https://get.pprbt.dev/selfhost | sh
```

It installs `pbh` and starts setup. Run the same command again to go on with a setup you did not finish.
Later, `pbh` opens its home screen: what runs, updates, diagnostics, a sign-in link for the admin panel, and the settings.

## Setup

Choose **New installation**. Setup then asks:

1. **What should run on this machine?** Everything, or tick the parts that run next to the server.
2. **Which domain should Paperboat use?**
3. **What is this region called?** Then **What is the region's ID?** (suggested from the name) and **What is this node's ID?** (suggested as `<region ID>-1`). Asked only when this machine runs the server and a node. They become the region and the node's address, such as `mumbai-1.<domain>`. The region ID and node ID are fixed once the node exists; the region's display name can be changed later in the admin panel.
4. **Where is its DNS managed?** Then that company's token, which setup checks.
5. **What is your email address?** It is the first admin's address and the one certificates are made for.
6. **How often should the database be backed up?** Then whether to save every change too, for how many days, and where.

If your shell uses a proxy to reach the internet, setup takes it over. The list at the end shows it as **Internet proxy**, where you
can change it or take it out.

It then shows your answers. Install now, save and finish later, or change an answer. Esc goes back one question; on the
first one it stops and changes nothing.

With everything on this machine, the database and the files are here too. To use your own S3 storage, set it in the admin
panel under Settings, Server. To use a PostgreSQL you already have (17 or newer), change the line **Database**. Your connection string is used exactly as you give it:
without `sslmode` in it, the connection is encrypted only if your database offers it, and its certificate is not checked. With
`sslmode=verify-full` it is.

The last screen shows a one-time link into the admin panel, the addresses of the admin panel and the console, and the ports
your provider's firewall must let in. If you set up backups, it also shows your **recovery key**, only this once. Store it
somewhere else: nobody can restore a backup without it.

## Set up without questions

For scripts and AI agents: no step here asks anything. You need the same machine, domain, DNS key and open ports as
[above](#what-you-need). Run it as root, or as a user whose `sudo` asks for no password.

**1.** Install `pbh`, and Docker when it is missing. Without a terminal the command installs them, then stops and asks you to run `pbh setup` in a terminal. `setsid` takes the terminal away:

```sh
setsid -w sh -c 'curl -fsSL https://get.pprbt.dev/selfhost | sh' </dev/null
```

**2.** Write the DNS key and the settings, each in a file that only root can read. This is everything on one machine, without
backups:

```sh
sudo install -d -m 0755 /etc/paperboat
sudo install -m 0600 /dev/stdin /etc/paperboat/dns-token <<'EOF'
your Cloudflare API token
EOF
sudo install -m 0600 /dev/stdin /etc/paperboat/paperboat.env <<'EOF'
PAPERBOAT_PARTS=server,console,admin,storage,database,node,tracker,watcher
PAPERBOAT_DOMAIN=boat.example.com
PAPERBOAT_OPERATOR_EMAIL=you@example.com
PAPERBOAT_DNS_PROVIDER=cloudflare
PAPERBOAT_DNS_API_TOKEN_FILE=/etc/paperboat/dns-token
PAPERBOAT_BACKUP_TO_TYPE=none
EOF
```

The token needs **Zone / DNS / Edit** and **Zone / Zone / Read**. The machine's public address is found by itself; to give
another one, add `PAPERBOAT_ADDRESS`. When this machine runs the server and a node, also set `PAPERBOAT_REGION_NAME`
(such as `Mumbai`), `PAPERBOAT_REGION_ID` (such as `mumbai`) and `PAPERBOAT_NODE_ID` (such as `mumbai-1`): `pbh apply`
refuses a missing one instead of inventing a region or ID. The region ID and node ID are fixed once the node exists.

**3.** Check the file. This downloads the images and reads your DNS records, but sets nothing up:

```sh
pbh apply --check
```

**4.** Set it up. This takes some minutes:

```sh
pbh apply
```

**5.** Get the first admin's link. It works once, for one hour, and a person has to open it, to choose the password and set up
the second factor:

```sh
pbh admin link
```

Each command ends with exit code 0 when it worked. Otherwise its message says what to do; then run it again. Code 4 from
`pbh apply` means that Paperboat runs, but a later step failed. One exception: when step 1 cannot download anything, it still ends
with 0, and there is no `pbh` afterwards.

The first `pbh apply` prints such a link too, and with backups turned on also the **recovery key**, only that once. Keep its output
private and store the key somewhere else.

## First sign-in

Open the link from the last screen. It works once, for one hour. Enter your name (required, up to 80 characters), choose a password of 12 or more characters and set up the second factor in any authenticator app. The same
account signs in to the console at `app.<your domain>` and to the admin panel at `admin.<your domain>`.

At first only invited people can join. Change that, and add sign-in providers, in the admin panel under **Settings**,
**Sign-in**. For a provider you need its issuer address, and a client ID and secret from an app you create there; the
admin panel shows the callback addresses to enter. Enter the **Sign-out address** as the provider's back-channel logout
address: when somebody's session ends there, the console and admin panel sessions it began end at once, while `pb`, the
Paperboat app, joined computers, API tokens and passwords of that person keep working. Not every provider sends this (Okta,
Microsoft Entra ID and Google do not).

Whoever then makes an account by themselves, with a password or through a provider, waits until an admin approves them. The
bell of the admin panel says how many wait; approve or decline them under **Users**. Declining deletes the account, and
who still waits after 30 days is declined. With a mail server set, admins get a mail about new people, and a person gets one once
approved. People you invite never wait. To let everybody in at once, set **Approval** to **Automatic** under **Sign-in**.

Locked out, or the link ran out? Run `pbh admin link` on the server. It prints a new link that works once, for
one hour.

## Add a computer and the Paperboat app

**A computer** (Linux, macOS or Windows): in the console, on **Machines**, choose **Add machine** and run the command it
shows on that computer. The command first drops any old enrollment on that computer (`pb reset`), so a computer that belongs
to another server moves here. The machine on that other server stays there until you remove it.

**The Paperboat app**: on the sign-in screen choose **Use a different server**, enter `https://api.<your domain>`, then
**Use server**.

When files are sent to an app machine while Paperboat is closed, your server wakes the app through Google's push service. There is
nothing to set up, and no Google account or Firebase project is needed. The message is empty: Google learns that the app
was woken, not for which files. The server must be able to reach `https://fcm.googleapis.com`. Without that, or on a phone
without Google Play services, the files arrive when the app is opened.

## First steps

Run these on a computer you added. `studio` stands for the name of another one:

```sh
pb connect studio               # a terminal on studio
pb send report.pdf --to studio  # a file into studio's Paperboat Inbox
pb share report.pdf             # a web link to a file
pb tunnel 3000                  # a public address for port 3000 here, until you press Ctrl+C
```

`pb help` lists the rest.

## A second machine

**More places for tunnels and relay**: in the admin panel open **Regions**, choose a region, then **Add node**.

**Routing and regions**: a new machine measures all regions first so the workspace's first pair starts with the closest two. On **Network**, **Routing** shows **Tunnels** and **Relays**. For your own tunnel nodes, **Automatic (closest)** keeps the closest two regions; picking by hand chooses one region and an optional backup. A TCP or UDP tunnel keeps its region, address and port. Only switching between global nodes and your own gives it a new address, and a new port when the number is taken. The switch first shows those tunnels and the web tunnels that need your own domain. On your own nodes a TCP or UDP tunnel is always at `<region>.<own domain>:<port>`, which leads to every node of the region. Add the domain and the region's DNS record on **Domains** first: without them, creating such a tunnel or switching with one is refused. You can choose a region for a new TCP or UDP tunnel only when you picked your own region pair by hand (at most two).

**The console, the admin panel, the file storage, the error tracker or the watcher elsewhere**: in the admin panel open
**Servers**, choose **Add server**, tick what it runs, and run the command it gives you on the new machine.
If the admin panel is to go there from the start, run `pbh admin machine console,admin` on the server's machine: it prints that command.
For the file storage, first take `storage` out of `PAPERBOAT_PARTS` on the server's machine and run `pbh apply`. Paperboat then stores new
files on the new machine by itself. Files stored before stay on the server's machine, in `/var/lib/paperboat-selfhost/storage`, and can't be opened any more.
For the error tracker, first take `tracker` out in the same way. Its data stays: it is in Paperboat's database, which now also lets in
that one machine, over TLS and only into the tracker's part. The database restarts for it, so Paperboat is away for a few seconds. When
the new machine can't reach port 5432 of the database's machine, its command says so: open it in the firewall, for that machine only.
**Remove server** closes the database again. With the database on a machine of its own, first add the new machine's address to
`PAPERBOAT_DATABASE_CLIENTS` there and run `pbh apply`, and take it out again after **Remove server**.

**The database on its own machine**: run the install command there first, choose **Join my existing
installation** and **Database**. It ends with a **connection string**, which also contains the certificate and
the backup keys: keep it private. When you set up the server, choose **Let me choose**, untick **Database**, and paste it when setup asks
for your database's connection string. The database's machine looks after itself: run `pbh update` on it for a new version.

## Change a setting later

Everything is in one file, `/etc/paperboat/paperboat.env`, one `NAME=value` per line. For a secret kept in its own
file, write `NAME_FILE=/path/to/it`. A comment goes on its own line, starting with `#`.

```sh
pbh apply --check   # check the file without changing anything
pbh apply           # put it into effect
```

An internet proxy goes in `PAPERBOAT_HTTP_PROXY`, `PAPERBOAT_HTTPS_PROXY` and `PAPERBOAT_NO_PROXY`.

## Other websites on this machine

Paperboat has ports 80 and 443 on the server's machine. To serve another website there, write a
[Caddy](https://caddyserver.com/docs/caddyfile) file for it that ends in `.caddy`, such as
`/etc/paperboat/sites/shop.caddy`, and run `pbh apply`:

```
shop.example.com {
	reverse_proxy 127.0.0.1:8000
}
```

- Point the name at this machine yourself. Its certificate is made and renewed for you.
- `127.0.0.1` is this machine: publish the website's port there, with Docker as `-p 127.0.0.1:8000:80`.
- Only https on port 443, whole names, and none that Paperboat uses. With tunnels on this machine, `http://` does not
  lead to https for it. A file it names must be in `/etc/paperboat/sites` too.
- `pbh apply` refuses a file with a mistake and says where; everything goes on as before. Uninstall leaves the files alone.

## Updates

Press **Update to** and the version under **Settings, Updates** in the admin panel, or run this on the server:

```sh
pbh update
```

Every machine is updated, one after the other, and terminals keep running. Automatic updates are off; you can turn on
a daily one on the same page.

On the server, the new version starts beside the old one and takes over step by step. If it does not stay healthy, the
old one keeps serving and you see why. `pbh update --to VERSION` goes to a version you name, also an older one.

## Backups and restore

The backups hold the database: accounts, computers and settings. Recordings and other files are not in them, so copy
the file storage yourself.

Where they go is in the settings file, because a restore needs it when the server is gone. `PAPERBOAT_BACKUP_TO_TYPE` names the
place (`s3`, `azure`, `gcs`, `sftp` or `disk`, or `none` for no backups), and the `PAPERBOAT_BACKUP_TO_*` settings for that type
give the rest. A second place goes in the `PAPERBOAT_BACKUP_ALSO_TO_*` settings. When you first name a place, setup or `pbh apply`
shows the **recovery key** once: store it somewhere else.

When they run and how long they are kept is in the admin panel under **Settings**, **Server**. At first that is every day at 01:00
and 14 days. A change reaches the database's machine within five minutes; until then, and while the server is down, backups go on
as before.

**On a new machine**: switch the old one off, run the install command and choose **Restore from a backup**.
Say where the backups are, give the recovery key and pick the newest state or a moment. It installs the version that
made the backup and checks it before the new machine takes over. When it asks, copy the old machine's files over.

Without questions, give a file with the backup place's `PAPERBOAT_BACKUP_TO_` settings (or `PAPERBOAT_DATABASE_DSN`) and
the recovery key file: `pbh restore --from FILE --recovery-key-file FILE`.

**Back in time** on a running server, with your own moment:

```sh
pbh restore --to '2026-12-22 14:30'
```

## Mail

Without a mail server Paperboat sends no mail, and shows invitation and reset links for you to copy. Set one in the admin
panel under **Settings**, **Server**: its name, port 587 (STARTTLS) or 465 (TLS), the user name, the password and the address
mail comes from. It works at once, without a restart. **Send test mail** sends one to you and shows what the mail server
answered if it fails. The password is stored encrypted and never shown again.

The watcher gets the mail server from the server with its next report and keeps it in a file only root can read, so that it can
mail you when the server is down.

## Links

The support email, the privacy policy and the status page are in the admin panel under **Settings**, **Server**. The console's
menu, the app's About page and mails show them. One you leave empty is not shown.

## Optional

Add the settings to the file, then run `pbh apply`.

### GitHub

Config sync needs none of this. It works with any Git URL, and people connect their GitHub account with an access token
they make on GitHub. A team's owner or admin connects its repository the same way, with a token for only that repository, with
the Contents permission set to Read-only and nothing else. That token stops working when its maker loses access to the
repository on GitHub; paste a new one then. Members' machines have the token, so when somebody leaves the team, delete it on
GitHub and connect a new one.

A GitHub App of your own replaces the tokens: people sign in to GitHub and pick a repository, and each machine gets access to
one repository only. Make it in the admin panel under Settings, GitHub, with one button. There is nothing to copy and no
restart. After that, everyone connects their account once more, and teams connect their repositories again. Paperboat tells them, and
their repositories and the files on machines stay. Removing the app there goes back to tokens.

### Error tracker

With everything on this machine, `pbh` also runs an error tracker, GlitchTip, at `errors.<domain>`. There is nothing more to set: the
server, the console, the admin panel, the relays and edges, `pb` and the app report to it, and the admin panel shows the errors, the
slow requests and the logs under **Errors**. `pbh` gives it the source maps of the console and the admin panel, so an error there
names the real file and line. To sign in to the tracker itself, run `pbh admin link` on its machine: it prints a link to choose a password.

It has a database of its own beside Paperboat's and can never hold Paperboat up. It takes at most 512 MB of memory and 5 GB of
database, stops while less than 2 GB of the disk are free, and takes 5,000 errors and 100,000 log lines a day of each part. Errors stay
30 days, log lines seven. It sends no mail: the admin panel's Problems do that. A database backup holds its data too. Its files, the
source maps, are not in it; `pbh` gives them again after a restore.

A log line holds the programs' own words and a fixed list of fields such as a status or a duration, never an address, a name, an ID
or a path. The journal of each machine keeps the whole line.

To give it another address, set `PAPERBOAT_ERROR_TRACKER_HOST`; it must be under your domain. To run none, take `tracker` out of
`PAPERBOAT_PARTS`; its data stays until `pbh uninstall`. To use a tracker of your own, take it out and give the address, from Sentry
or anything that speaks its protocol:

```sh
PAPERBOAT_SENTRY_DSN=https://key@tracker.example.com/1
```

Put it into the settings file of the server's machine and run `pbh apply` there. Your own tracker does not get the source maps, so
errors of the console and the admin panel show shortened code there.

Relays and edges, also those a person or team brings, need no address: they send their own program errors to the server they are
connected to, and it passes them on to your tracker. A report says what failed and where in the program. It holds no visitor's
address, no host or tunnel name and no error text. Their log lines go the same way. While the server is away, reports wait on the node. To turn them off, put
`PAPERBOAT_TELEMETRY=off` into the settings file of the node's machine and run `pbh apply` there. A node with a
`PAPERBOAT_SENTRY_DSN` in its own settings file, or installed with `--sentry-dsn`, reports there instead; `pbh install
--remove-sentry-dsn` takes an installed one away.

The admin panel can also show what your own tracker collected. For that the server has to read from it. On the machine of the server
add:

```sh
# the tracker's own address, as you open it in a browser
PAPERBOAT_SENTRY_API_BASE_URL=https://tracker.example.com
# the names in the tracker's addresses; several projects are separated by commas
PAPERBOAT_SENTRY_ORGANIZATION=my-company
PAPERBOAT_SENTRY_PROJECTS=paperboat
# a token made in the tracker that may read organizations, projects and events, and nothing else
PAPERBOAT_SENTRY_API_TOKEN_FILE=/etc/paperboat/tracker-token
```

Without these four the Errors page shows only what Paperboat itself recorded.

`pb` and the Paperboat app send their error reports to your server, never to us. You find them in the admin panel under Errors,
with the program, its version and the person whose computer or phone it was; no tracker is needed. With an error
tracker they go there too. A report says what failed and where in the program. It holds no error text, no
names, addresses, files or terminal text, and it is kept for seven days. The first ones are sent once the person has signed in or
the computer is paired. To turn them off, run `pb config set telemetry off` on a computer, or turn off Send error reports in the
app's settings. A computer that uses both your server and ours sends its reports nowhere when it cannot tell which one they are about.

`pbh` itself is different: it reports its own errors to us, from installing and setup to updates and crashes. A report holds
what failed and where in `pbh`, its version, and a random number for the machine that means nothing elsewhere. It holds no host
name, domain, address, email, path or setting; like any connection it comes from your IP address. To switch it off put
`PAPERBOAT_TELEMETRY=off` into the settings file, or, before there is one, add `--no-telemetry` to `pbh setup` or
`PAPERBOAT_TELEMETRY=off` before the `sh` of the install command. Without these reports we can help you less when something
breaks. With `PAPERBOAT_SENTRY_DSN` set, `pbh` reports there and not to us; the tracker `pbh` runs changes nothing here.

### PostHog

Set it in the admin panel under **Settings**, **Server**. The first two fields send the events of the server and the console to
your PostHog. The other three let the panel's Analytics page read the numbers; the personal API key needs to read queries and
nothing else, is stored encrypted and is never shown again. A change holds within seconds, without a restart.

## Uninstall

```sh
pbh uninstall
```

This stops Paperboat and removes its containers, firewall rules and `pbh`. Your settings, certificates and database
stay, so you can install again.

To delete them too, say so in the same command. This cannot be undone, so it asks first (in a script, add `--yes`):

```sh
pbh uninstall --remove-data
```

A database you brought yourself is never touched.
