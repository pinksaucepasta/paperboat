---
title: "Recipes: set up a hundred machines in one command"
description: A recipe gives every new machine its access, secrets, config and previews before you ever log in to it.
date: 2026-12-02
---

Most new machines start the same way: install a few things, copy secrets over, add the machine to the right groups, open a port so someone can see what it runs. Do that for one machine and it's a chore. Do it for every sandbox, agent, pull request and CI runner and it's a job.

A recipe does it once. You write down what a new machine should have, and every machine that installs Paperboat with the recipe's token joins your account already set up.

## What a recipe sets up

- **Tags**, and through them what the machine may reach.
- **ENV vaults** it reads its secrets from.
- **The repository** it takes its config from.
- **Previews and tunnels** it opens.
- **When it's removed**, for example 30 minutes after it goes offline.

A recipe file is short:

```jsonc
{
  "tags": ["sandbox"],
  "remove_after_offline": "30m",
  "env": {"vaults": ["sandbox-env"]},
  "preview": [{"port": 3000, "ttl": "2h"}],
}
```

Run `pb recipe create -f sandbox.jsonc` and you get a token. Save it as a secret named `PB_RECIPE` in your CI, your cloud provider or your sandbox platform, and pass it to the install. The install never stops to ask anything, so it works where nobody is watching.

## What people use it for

- **Development sandboxes**: a fresh machine per branch or per developer, with secrets and config already there.
- **Agents**: each coding agent gets its own machine that can reach only what the recipe allows.
- **Pull request reviews**: every pull request gets a machine and a preview link reviewers can open right away.
- **Tests and CI**: runners join, run and clean themselves up.

## Limits and safety

One recipe can start as many machines as your plan allows: 100 on Free, 1,000 on Pro. Set `max_machines` for a lower ceiling.

A token pairs new machines for 90 days by default, up to a year, and can only do what its recipe allows. If one leaks, rotate the recipe for a new token or revoke it. ENV vaults stay end-to-end encrypted: the key to read them is in the token, which only you and your machines have.

## Try it

`pb recipe schema` prints every key, limit and example, so you, or your agent, can write a recipe without guessing. The [Recipes page](/features/recipes/) has the rest.
