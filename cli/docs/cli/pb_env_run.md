## pb env run

Run a command with your workspace ENV in its environment

### Synopsis

Run a command with the ENV of the active workspace merged into its environment, for scripts and CI where no shell hook is installed. Values go straight to the child process: never to disk, logs or its arguments. Stdin, stdout, stderr, signals and the exit code pass through. If the ENV cannot be loaded, the command does not run.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb env run -- <command> [args...] [flags]
```

### Examples

```
  pb env run -- npm test
  pb env run --workspace my-team -- ./deploy.sh --prod
```

### Options

```
  -h, --help   help for run
```

### SEE ALSO

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team

