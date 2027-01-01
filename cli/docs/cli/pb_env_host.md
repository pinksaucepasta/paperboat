## pb env host

Check whether a machine has received its variables

### Synopsis

Machines receive variables by themselves, a new one as soon as the console or a pb service where your variables are unlocked is running. On a Linux desktop with a keyring the service cannot open them; there the console, pb env set or pb env unlock does it. Use show when a value you set does not appear on one: it says whether this machine published your variables and applied them, without showing any value.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb env host [flags]
```

### Options

```
  -h, --help   help for host
```

### SEE ALSO

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team
* [pb env host show](pb_env_host_show.md)	 - Show whether a machine has received its variables

