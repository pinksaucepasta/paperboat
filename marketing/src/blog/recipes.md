---
title: "Recipes: how my test sandboxes turned into a product"
description: Why I built recipes for my own test sandboxes, how a new machine sets itself up, and what a leaked token can reach.
date: 2026-12-02
---

Every change to pairing, install, previews or revoke needs a clean machine to test on. Getting one to boot was never the hard part. The hard part came after: pair it to a test account, give it the right secrets, point it at a config repo, open a preview port, and delete it later so the machine list doesn't turn into a graveyard.

I tried cloud-init and a few tools like it. They got me a booted machine with packages on it. Everything after that was glue, and I rewrote the glue for every new kind of sandbox.

So I wrote it once, inside `pb`. It began in mid-October as enrollment tokens that only my own test machines used. A month later it had grown enough that it replaced the API tokens I had been handing to machines, and it got a name: recipes. Recipes, config sync and policy now share one file format, `.jsonc`, so there is one thing to learn instead of three.

I'm still the heaviest user.

When I need a lot of sandboxes at once I start a batch on boat.dev, the sandbox provider I test most things on. Each one runs the install one-liner with a recipe token in `PB_RECIPE`, and by the time it's up it is in my account, tagged, with its secrets, its dotfiles and a preview open. When I'm done I do nothing. The recipe's `remove_after_offline` deletes them once they've been offline long enough.

## What it looks like

Most people will make recipes in the console: pick the tags, the vaults, the config repo and the previews, and it gives you the token. Under the hood a recipe is a small file, and you can write that file yourself if you'd rather keep it in git. This one is for a CI runner:

```jsonc
{
  "tags": ["ci"],
  "max_machines": 20,
  "remove_after_offline": "30m",
  "env": {"vaults": ["ci-env"]},
  "config": {"repository": "dotfiles"},
  "preview": [{"port": 3000, "ttl": "2h"}],
}
```

`pb recipe create -f ci.jsonc` checks the file on your computer, names the recipe `ci` after the file, and prints the token once, along with the install one-liners for Linux, macOS and Windows. The console shows you the same. The token starts with `pbr_`, and it goes into a secret called `PB_RECIPE`.

Every machine from this recipe pulls the `dotfiles` config repo when it joins, so your shell, editor and git settings are there from the first login. The values in `ci-env` are set in every shell on the machine, so `npm test`, a terminal you open from the console and an agent's commands all see them without any extra step.

In GitHub Actions the token is a repository secret. One step runs the install one-liner with `PB_RECIPE` in its environment, and the next step is whatever the job does. While the job runs, port 3000 has a preview link for two hours.

The install never prompts, because nobody is there to answer. It needs root or passwordless sudo, and if it has neither it fails straight away. A CI job stuck on a password prompt for an hour is worse than one that fails. It also checks that `PB_RECIPE` looks like a token before it downloads anything, and running it twice is harmless: the second run says the machine is already paired and exits. That last part matters for cloud-init, where the same line in user-data can run again on a reboot. The token goes into `docker run -e PB_RECIPE` the same way, and into sandbox platforms, agent machines and pull request review boxes.

## What a leaked token can reach

CI secrets leak. Build logs get pasted into issues, and pull requests from forks run code you didn't write. So most of the design work went into making a leaked token worth as little as possible.

Your computer makes the token, and the server never sees its secret part. From that secret a machine derives two values with HKDF-SHA256. One is an auth value it sends to the server, which keeps only a SHA-256 hash of it. The other is an X25519 private key that stays on the machine. When you create the recipe, your computer (or your browser, in the console) wraps the key of each vault it lists to the matching public key (HPKE, AES-256-GCM). So the server holds hashes and wrapped keys, and can't read a single vault value.

The flip side is simple. Whoever has the token can derive that private key and read the vaults the recipe lists. Only those: no other vaults, no other workspaces.

A recipe has no user-group field. Machines get tags, and `reach` rules say what a machine may touch, like `tag:ci` with only `exec` and `files` allowed. The example above has no `reach` at all, and that is the default: nothing. Pairing creates the machine, adds its tags and shares it into the team in one transaction, so a recipe machine is never briefly untagged.

Inside those rules, a token holder can pair new machines into that one workspace until the token expires or hits `max_machines` or the plan's limit. They act with the creator's rights and never more. Anything outside `reach` gets a 403 `outside_recipe_reach`. They can't manage recipes or make the token live longer, and recipe machines can only pull config, never push it.

Only a personal account's owner, or a team's owners and admins, can create a recipe. If the creator loses those rights, the recipe loses them too, right then. If the creator leaves the team, the recipe is revoked.

Tokens expire after 90 days unless you say otherwise. The most you can ask for is 365, and there is no `never`. To keep one going, you rotate it.

Rotate and revoke do different jobs. Rotating gives you a new token, the old one stops working at once, and the machines that already joined keep running. Revoking kills the token and removes every machine that came from it. Both show what will change before they do it, in the console or with `pb recipe rotate` and `pb recipe revoke`.

Neither one changes your vault keys. I decided that early: taking someone's access away shouldn't quietly re-key vaults that other machines and people still use. A vault gets a new key only when you ask for one. So if a token leaks, rotate it, assume everything in the vaults it could read is out, and change the secrets that matter.

## What's still rough

A recipe can't run your own commands yet. Your CI job or cloud-init does that part. Config only flows one way, from your repo to the machines, so a hundred sandboxes can't write back to it. And on Windows the install needs an administrator PowerShell, which is fine on a hosted runner and annoying on your own desktop.

If you want an agent to write recipes for you, give it the [recipe schema](#): every key, limit and example, exact. `pb recipe schema` prints the same thing.

I change things as people run into them, and most of what's above came from me running into it first. If you use a CI system or sandbox platform I haven't tried, I'd like to hear what broke.

Paperboat is one person, and the code is open source at [github.com/paperboat-oss](https://github.com/paperboat-oss). Issues and pull requests are welcome, from a typo fix to a new install target.
