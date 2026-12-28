## pbh completion zsh

Generate the autocompletion script for zsh

### Synopsis

Generate the autocompletion script for the zsh shell.

If shell completion is not already enabled in your environment you will need
to enable it.  You can execute the following once:

	echo "autoload -U compinit; compinit" >> ~/.zshrc

To load completions in your current shell session:

	source <(pbh completion zsh)

To load completions for every new session, execute once:

#### Linux:

	pbh completion zsh > "${fpath[1]}/_pbh"

You will need to start a new shell for this setup to take effect.


Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh completion zsh [flags]
```

### Options

```
  -h, --help              help for zsh
      --no-descriptions   disable completion descriptions
```

### SEE ALSO

* [pbh completion](pbh_completion.md)	 - Generate the autocompletion script for the specified shell

