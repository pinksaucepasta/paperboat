## pb ssh doctor

Check SSH integration for a machine

### Synopsis

Check SSH integration for a machine

Check the selected machine's managed SSH configuration and local integration. It reports actionable findings without approving a changed host identity. On Windows it also says when Git would use its own ssh, which cannot use the Paperboat agent, and the one command that points Git at the built-in OpenSSH: git config --global core.sshCommand C:/Windows/System32/OpenSSH/ssh.exe.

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

