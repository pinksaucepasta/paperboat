## pb ssh doctor

Check SSH integration for a machine

### Synopsis

Check the selected machine's managed SSH configuration and local integration. It reports actionable findings without approving a changed host identity. On Windows it also says when Git is not set up to reach your machines over ssh; pb install does that.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb ssh doctor <machine> [flags]
```

### Examples

```
  pb ssh doctor homelab
  pb ssh doctor homelab --json
```

### Options

```
  -h, --help   help for doctor
      --json   print JSON
```

### SEE ALSO

* [pb ssh](pb_ssh.md)	 - Connect to a machine with OpenSSH

