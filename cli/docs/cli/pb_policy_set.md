## pb policy set

Validate and save a workspace policy file

### Synopsis

Check a policy file locally, validate it on the server against the saved
policy, print any errors, test results and the access each change grants or
removes, then save it. A save that changes anyone's access asks for
confirmation; --yes confirms the printed changes without asking. --dry-run
stops after validation. Use - to read the file from standard input.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb policy set <file|-> [flags]
```

### Examples

```
  pb policy set policy.jsonc
  pb policy set policy.jsonc --dry-run
  pb policy get | pb policy set - --yes --message "tidy"
```

### Options

```
      --dry-run          validate and print the changes without saving
  -h, --help             help for set
      --message string   describe the change in the version history
      --yes              confirm the printed access changes without asking
```

### SEE ALSO

* [pb policy](pb_policy.md)	 - Read, test and change the workspace access policy

