## pb completion fish

Generate the autocompletion script for fish

### Synopsis

Generate the autocompletion script for the fish shell.

To load completions in your current shell session:

	pb completion fish | source

To load completions for every new session, execute once:

	pb completion fish > ~/.config/fish/completions/pb.fish

You will need to start a new shell for this setup to take effect.


Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb completion fish [flags]
```

### Options

```
  -h, --help              help for fish
      --no-descriptions   disable completion descriptions
```

### SEE ALSO

* [pb completion](pb_completion.md)	 - Generate the autocompletion script for the specified shell

