---
title: Paperboat is in public alpha
description: Anyone can sign up, or run it themselves. What works today, what may still change, and how to tell us what breaks.
date: 2027-01-01
---

Paperboat is open to everyone as a public alpha. Install it on your machines and you can use each one like it's right in front of you: terminals that keep running, files, private addresses for every port, and links you can share.

## What you can do today

- **Terminals** that keep running when your laptop sleeps or the network drops, and show you what you missed. Share one with someone, or record it and play it back later.
- **Remote commands**, SSH, scp and rsync to every machine, with no keys to copy.
- **Files** sent straight to any machine, where they land in its Inbox.
- **Private access**: an HTTPS address for every port on every machine, just for you.
- **Services**: a private name for a NAS, a printer or a whole network that one of your machines can reach. Nothing to install on the devices themselves.
- **Exit node**: browse the internet through one of your own machines.
- **Tunnels**: put a web app, a TCP or a UDP service online, for an hour or for good, on our address or your own domain. You see each request and can send it again.
- **ENV and config sync**: the same secrets and dotfiles on every machine. Secrets are encrypted before they leave yours.
- **[Recipes](/blog/recipes/)**: set up one machine or a hundred the same way, with one command.
- **Teams**: share machines one permission at a time, write the rules down in a policy file, and look things up in the audit log. Companies can sign in with their own provider.
- **AI agents**: let Claude Code, Cursor or Codex use your machines over MCP, with only the access you give them.

It runs on Linux, macOS and Windows. There is a [web console](/features/console/) for everything above and an [app for Android](/apps/).

## Run it yourself

The source is open, and you can [run all of Paperboat on your own server](/features/self-hosting/), for free and without plan limits. One command starts the setup, and the same tool, `pbh`, does updates, backups and restores. You need a Linux server with a public address and a domain.

There is a middle way too. Keep your account with us and add a server of your own, and your tunnels and relayed connections go through it. That traffic has no limit and costs nothing, on every plan.

## What alpha means

Everything above works. Some of it will still change while we learn how people use it: commands, limits and parts of the console may move.

Terminals, files and private access between your machines are end-to-end encrypted, and go directly from one to the other where the network allows. That doesn't change in the alpha. [Security](/security/) says exactly what we can and can't see.

## What comes next

An MCP gateway for your own tools, screen access, an SDK, more regions and apps for iPhone and the desktop. The [roadmap](https://github.com/paperboat-oss/paperboat/blob/main/ROADMAP.md) has the whole list, in rough order and without dates. Tell us there if something you need is missing or too far down.

## Get started

Paperboat is free for personal use, with no card needed. Copy the install command from the [home page](/#install) and run it on each machine you want to reach. [Pricing](/pricing/) has the plans for teams, and the [docs](https://docs.paperboat.cloud/quick-start) take you through the first five minutes.

## Tell us what breaks

You'll find rough edges. When you do, [tell us](/contact/) what you expected and what happened instead.
