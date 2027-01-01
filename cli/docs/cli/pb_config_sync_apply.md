## pb config sync apply

Apply the reviewed file configuration to this machine

### Synopsis

Read and resolve the machine configuration, preview its effective assignment, then apply the reviewed revision. It asks before changing anything; pass --yes to skip the question, and without a terminal the command needs --yes. Synced files are plaintext in Git, and prior content remains in repository history.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config sync apply [flags]
```

### Examples

```
  pb config sync apply
  pb config sync apply --yes
```

### Options

```
  -h, --help                help for apply
      --json                print safe effective projection as JSON
      --repository string   name of the connected repository to start with (pb config repository list)
      --yes                 do not ask for confirmation
```

### SEE ALSO

* [pb config sync](pb_config_sync.md)	 - Validate and apply this machine's configuration file

