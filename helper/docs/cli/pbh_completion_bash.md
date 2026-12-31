## pbh completion bash

Generate the autocompletion script for bash

### Synopsis

Generate the autocompletion script for the bash shell.

This script depends on the 'bash-completion' package.
If it is not installed already, you can install it via your OS's package manager.

To load completions in your current shell session:

	source <(pbh completion bash)

To load completions for every new session, execute once:

#### Linux:

	pbh completion bash > /etc/bash_completion.d/pbh

You will need to start a new shell for this setup to take effect.


Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh completion bash
```

### Options

```
  -h, --help              help for bash
      --no-descriptions   disable completion descriptions
```

### SEE ALSO

* [pbh completion](pbh_completion.md)	 - Generate the autocompletion script for the specified shell

