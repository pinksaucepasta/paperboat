## pb env hook

Load ENV in plain ssh and VS Code shells through a shell startup hook

### Synopsis

Without flags, print the hook line for a shell. --install adds that line to the shell's startup file (~/.bashrc, ~/.zshenv, ~/.config/fish/config.fish or, on Windows, the PowerShell profile.ps1 of Windows PowerShell and PowerShell 7; cmd.exe has no hook, use `pb env run -- <command>`) for the account logged in here and the active workspace, and defines a pb shell function, so in a new shell `pb env load` loads the values again into that shell (for one command without a hook: `pb env run -- <command>`); --uninstall removes it. VS Code Remote-SSH: after installing, run "Remote-SSH: Kill VS Code Server on Host" and reconnect. A machine paired from a recipe with ENV gets the values automatically, unless the recipe sets "env": {"shell": false}. A machine-wide install (root or an administrator: containers, root installs) reaches every shell (/etc/profile.d, the system bashrc, zshenv, fish), ssh, login and cron sessions (/etc/environment), services (systemd DefaultEnvironment, launchd daemons started after it via launchctl setenv, the Windows machine environment) and pb exec/ssh. When the Paperboat daemon runs as the signed-in user, they reach only that user's shells (~/.profile, ~/.bashrc, ~/.zshenv, fish) and pb exec/ssh. pb env hook --status says which. Running services see new or changed values after they restart; nothing is restarted for you. In a container: pb daemon start && pb env run -- <command> starts Paperboat, waits for the recipe ENV and runs the app with it.

This command does not support --json output; it rejects that mode before execution. Use --help --json for structured command help.

```
pb env hook [bash|zsh|fish|powershell] [flags]
```

### Options

```
  -h, --help        help for hook
      --install     add the hook line to the shell startup file and record the account and workspace
      --status      show whether the hook is installed and whose ENV it loads
      --system      with --install or --uninstall: this machine's recipe ENV in every shell, session and service (needs root or an administrator; machines from recipes get it automatically)
      --uninstall   remove the hook line from every shell startup file and forget the recorded choice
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

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team

