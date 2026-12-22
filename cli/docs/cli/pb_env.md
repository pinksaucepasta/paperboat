## pb env

Set environment variables for your machines or your team

### Synopsis

A variable is set for one of these:
  all your machines    pb env set <name>
  one machine          pb env set <name> --machine <machine>
  everyone in a team   pb env set <name> --team
The closest value wins: one machine, then all your machines, then the team. pb env list --machine <machine> shows which one a machine uses.

Values are encrypted on this computer; Paperboat stores only the encrypted form. A vault (pb env vault) is a separate set of variables for machines made from a recipe.

How an AI agent finds and uses a secret:
  pb env names                       which ENV names commands here receive (never values)
  pb env run -- <command>            run a command with those values in its environment
  printf %s "$SECRET" | pb env set NAME --value-stdin     store a secret the user gives you
Never print, echo or write a value to a file or log: let the program that needs it read it from its environment.
`pb env run` gives a command the whole workspace set; there is no per-name scoping.

With --json, this command group lists its available commands.

```
pb env [flags]
```

### Options

```
  -h, --help   help for env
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
* [pb env grants](pb_env_grants.md)	 - Accept team keys other members gave you
* [pb env hook](pb_env_hook.md)	 - Load ENV in plain ssh and VS Code shells through a shell startup hook
* [pb env host](pb_env_host.md)	 - Check whether a machine has received its variables
* [pb env import](pb_env_import.md)	 - Set every variable in a .env file
* [pb env init](pb_env_init.md)	 - Set up variables: choose the password that encrypts them
* [pb env list](pb_env_list.md)	 - List variables and who each is set for
* [pb env load](pb_env_load.md)	 - Load your workspace ENV into the current shell
* [pb env lock](pb_env_lock.md)	 - Lock your variables on this machine
* [pb env names](pb_env_names.md)	 - List the names of the ENV variables commands on this machine receive (never values)
* [pb env password](pb_env_password.md)	 - Change the password that unlocks your variables
* [pb env recover](pb_env_recover.md)	 - Forgot the password: use the recovery code to set a new one
* [pb env recovery](pb_env_recovery.md)	 - Create, replace or turn off the recovery code
* [pb env remove](pb_env_remove.md)	 - Forget your variables' keys on this machine
* [pb env reset](pb_env_reset.md)	 - Lost password and recovery code: delete your variables and start over
* [pb env resume](pb_env_resume.md)	 - Finish a change that was interrupted
* [pb env rotate](pb_env_rotate.md)	 - Replace your encryption key; your variables stay
* [pb env run](pb_env_run.md)	 - Run a command with your workspace ENV in its environment
* [pb env set](pb_env_set.md)	 - Set a variable; the value is typed hidden or read from stdin or a file
* [pb env team](pb_env_team.md)	 - Share a team's variables: give members the key, replace it, start over
* [pb env unlock](pb_env_unlock.md)	 - Unlock your variables on this machine
* [pb env unset](pb_env_unset.md)	 - Remove a variable
* [pb env vault](pb_env_vault.md)	 - Manage vaults: sets of variables for machines made from a recipe

