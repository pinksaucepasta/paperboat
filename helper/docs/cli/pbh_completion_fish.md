## pbh completion fish

Generate the autocompletion script for fish

### Synopsis

Generate the autocompletion script for the fish shell.

To load completions in your current shell session:

	pbh completion fish | source

To load completions for every new session, execute once:

	pbh completion fish > ~/.config/fish/completions/pbh.fish

You will need to start a new shell for this setup to take effect.


Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh completion fish [flags]
```

### Options

```
  -h, --help              help for fish
      --no-descriptions   disable completion descriptions
```

### SEE ALSO

* [pbh completion](pbh_completion.md)	 - Generate the autocompletion script for the specified shell

