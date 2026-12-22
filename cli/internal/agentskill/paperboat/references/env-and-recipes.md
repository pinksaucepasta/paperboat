# ENV and recipes

## ENV: names, never values

ENV variables are end-to-end encrypted. Commands get the values; you only need the names.

```sh
pb env names --json
pb env run -- ./deploy.sh
```

On another machine: `pb exec homelab --cwd /srv/app -- pb env run -- ./deploy.sh`.

- Let the program read the variable itself. Do not run `env`, `printenv`, `echo $NAME` or a debug mode that prints it.
- Do not write a value to a file, a log, a commit or a command line.
- `pb env run` gives the command every value of the workspace, so run only programs the person trusts.
- If ENV is locked, the person runs `pb env unlock`; it asks for their password.
- If a name is missing, tell the person which one and let them set it themselves: `pb env set STRIPE_API_KEY` asks for the
  value without showing it. Do not ask them to paste a secret into the chat.
- If a value shows up in some output anyway, do not repeat it. Say which name it was so they can replace it.

## Recipes: machines that set themselves up

A recipe is a file that says what a machine gets when it joins: tags, reach, ENV vaults, config, a preview or tunnel, and
when it is removed. It suits CI jobs, containers and throwaway VMs.

```sh
pb recipe schema
pb recipe list --json
```

1. Read the schema, then write the file, for example `ci.jsonc`. Give it the least reach that works.
2. Let the person run `pb recipe create -f ci.jsonc`. It prints a token once; that token is a secret, so you should not
   see it.
3. They save it as the secret `PB_RECIPE` where the machine starts. There `pb pair` joins with no question.

The same goes for `pb machine add` and `pb api-token create`: both print a secret, so the person runs them.
