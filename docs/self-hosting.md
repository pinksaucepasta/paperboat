# Host Paperboat yourself

You run the whole of Paperboat on your own machine, under your own domain. `pbh` sets it up and looks after it.

## What you need

**A machine**: Linux with systemd on amd64 or arm64, running Ubuntu 22.04, 24.04 or 26.04, or Debian 12 or 13,
and a user that can use `sudo`. Docker Engine is installed for you when it is missing.

**A domain**, or a part of one such as `boat.example.com`, with its DNS at a company Paperboat knows (setup lists
them), and an API key from that company. Below your domain Paperboat uses `api.`, `app.`, `admin.`, `files.`,
`*.tunnel.` and `*.runtime.`, and a name for each node and region. It makes, changes and deletes these DNS records
itself, and never touches a record it did not make.

**Open ports** in your provider's firewall, for a machine that runs everything:

| Protocol | Ports |
|---|---|
| TCP | 80, 443, 7272, 7274, 7277 |
| UDP | 443, 7273, 7274, 7275 |
| TCP and UDP | 10000 to 59999 (public TCP and UDP tunnels) |

## Set it up

Setup asks, in this order:

1. **What to do.** Choose "Set up my own Paperboat".
2. **Your domain.**
3. **The company that manages its DNS**, and that company's key. Setup tests the key by adding, reading and
   deleting a record.
4. **Your e-mail.** It is the first admin's address and the one certificates are made for.
5. **Where the parts run.** "Everything on this machine", or choose them yourself.
6. **The database.** Paperboat installs PostgreSQL on this machine, or uses one you already have (17 or newer).
   To give the database a machine of its own, first run `pbh` there and choose "Only the database here", then paste
   the line it prints in this step. That machine looks after itself: run `pbh update` on it for a new version.
7. **A mail server.** You can skip it.

It then shows what you will get. Set it up, save the settings and stop, or go back to any line. Esc stops and
changes nothing.

## Change a setting later

Everything is in one file, `/etc/paperboat/paperboat.env`, one `NAME=value` per line. For a secret kept in its own
file, write `NAME_FILE=/path/to/it`. A comment goes on its own line, starting with `#`.

```sh
pbh apply --check   # check the file without changing anything
pbh apply           # put it into effect
```

## First sign-in

Setup ends with a link into the admin panel at `admin.<your domain>`. It works once, for one hour, and makes the first
admin. For a new one, or later to let a locked-out admin back in:

```sh
pbh admin link
```

## Add a computer and your phone

**A computer** (Linux, macOS or Windows): in the console at `app.<your domain>`, choose **Add a machine** and run
the line it shows on that computer.

**The phone app**: on the sign-in screen choose **Use a different server**, enter `https://api.<your domain>`, then
**Use server**.

## Mail

Without a mail server Paperboat sends no mail. To add one, answer yes in setup, or add these to the settings file
and run `pbh apply`:

```sh
PAPERBOAT_SMTP_HOST=smtp.example.com
# 587 for STARTTLS, 465 for TLS
PAPERBOAT_SMTP_PORT=587
PAPERBOAT_SMTP_USERNAME=paperboat
PAPERBOAT_SMTP_PASSWORD_FILE=/etc/paperboat/smtp-password
PAPERBOAT_MAIL_FROM=Paperboat <paperboat@example.com>
```

## Optional

Add the settings to the file, then run `pbh apply`.

### GitHub

Config sync works with any Git URL and needs none of this. A GitHub App of your own lets people pick their GitHub
repositories, and lets teams connect theirs.

Create the App on GitHub with the callback address `https://api.<your domain>/v1/github/oauth/callback` and, for
repositories, read and write access to Contents and Administration. Then set:

```sh
PAPERBOAT_GITHUB_CLIENT_ID=...
PAPERBOAT_GITHUB_CLIENT_SECRET_FILE=/etc/paperboat/github-client-secret
PAPERBOAT_GITHUB_APP_ID=...
# the App's name as it appears in its GitHub address
PAPERBOAT_GITHUB_APP_SLUG=...
PAPERBOAT_GITHUB_APP_PRIVATE_KEY_FILE=/etc/paperboat/github-app.pem
```

### Error tracker

Your server sends no error reports unless you give it an address of your own, from Sentry or anything that speaks
its protocol (such as GlitchTip):

```sh
PAPERBOAT_SENTRY_DSN=https://key@tracker.example.com/1
```

### PostHog

To have the server send its product events to your PostHog:

```sh
PAPERBOAT_POSTHOG_CAPTURE_HOST=https://posthog.example.com
PAPERBOAT_POSTHOG_CAPTURE_KEY=...
```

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
