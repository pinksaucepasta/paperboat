## pbh completion powershell

Generate the autocompletion script for powershell

### Synopsis

Generate the autocompletion script for powershell.

To load completions in your current shell session:

	pbh completion powershell | Out-String | Invoke-Expression

To load completions for every new session, add the output of the above command
to your powershell profile.


Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh completion powershell [flags]
```

### Options

```
  -h, --help              help for powershell
      --no-descriptions   disable completion descriptions
```

### SEE ALSO

* [pbh completion](pbh_completion.md)	 - Generate the autocompletion script for the specified shell

