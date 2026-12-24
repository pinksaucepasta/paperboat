## pb login

Add this computer to your account, or sign in again, through browser approval

### Synopsis

Add this computer to your account, or sign in again, through browser approval

Open an approval link (printed with a code when this computer has no browser) on any device, sign in, choose the workspace and approve. A computer that is not on your account yet is added to the chosen workspace; one that already is only signs in again. Use --workspace to preselect the workspace, --name to choose the machine name and --ssh-port for an SSH server on another port (Linux, macOS). On a computer that is already added and signed in, login says where it stands; --fresh removes this computer's local setup and its machine record, then adds it again. When this computer's machine record was removed from the account, login adds it back as a new machine after you approve (same account only).

JSON output is supported with --json.

```
pb login [flags]
```

### Options

```
      --api-token string   sign in with this API token instead of browser approval (- reads it from stdin; or set PAPERBOAT_API_TOKEN)
      --change-account     sign in with another account after browser approval
      --fresh              remove this computer's setup and machine record, then add it again
  -h, --help               help for login
      --json               print approval and sign-in states as JSON
      --name string        machine name for this computer when login adds it
      --no-browser         print the approval link without opening a browser
      --reauth             authenticate the current account again
      --ssh-port uint      port of the SSH server already running here, when login adds this computer (Linux, macOS)
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

