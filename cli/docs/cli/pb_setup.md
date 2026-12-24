## pb setup

Set up this machine for Paperboat

### Synopsis

Enroll this machine in the signed-in account and set it up: create its Inbox, install the
running executable as the Paperboat service, and register its managed SSH target. To add a
computer, use pb login; setup runs the same steps again to repair one, and signs you in first
when you are signed out. --name chooses the machine name (the policy decides who may use what on it), and
--ssh-port names the loopback port of the SSH server already running here (default 22).

On Windows, setup prepares OpenSSH first and may ask for administrator approval. On macOS a
hostname such as Name.local is shortened to its first label for the machine name.

JSON output is supported with --json.

```
pb setup [flags]
```

### Examples

```
  pb setup --name studio
  pb setup --name studio --ssh-port 2222
  pb setup --name studio --json
```

### Options

```
  -h, --help                help for setup
      --json                print JSON
      --name string         machine name
      --ssh-port uint       existing loopback sshd port (default 22)
      --state-root string   runtime state directory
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

