## pb config sync apply

Apply the reviewed file configuration to this machine

### Synopsis

Apply the reviewed file configuration to this machine

Read and resolve the machine configuration, preview its effective assignment, then apply the reviewed revision. It asks before changing anything; pass --yes to skip the question, and without a terminal the command needs --yes. Synced files are plaintext in Git, and prior content remains in repository history.

Configuration commands distinguish local CLI settings from synchronized repository content. Inspect current state before changing it; synchronization reports conflicts instead of silently overwriting one side. The --json option provides structured output for scripts where supported.

JSON output is supported with --json.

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
      --repository string   registered repository ID or name for initial bootstrap
      --yes                 do not ask for confirmation
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb config sync](pb_config_sync.md)	 - Validate and apply this machine's configuration file

