## pb daemon

Take this machine online or offline and show Paperboat's state

### Synopsis

Take this machine online or offline and show Paperboat's state

Take this machine online (start) or offline (stop), restart Paperboat's host, or show the Paperboat service's state. The computer's Paperboat user runs these directly; an administrator runs them with sudo (or from an administrator terminal on Windows). In a Linux container without systemd, pb daemon --foreground is the container's main command: it enrolls the machine on its first start from PAPERBOAT_ENROLLMENT_CREDENTIAL (a token from pb machine add), keeps the enrollment in the state volume so a restart needs no token, runs the Paperboat service as an unprivileged runtime user and stops cleanly on SIGTERM. To start it in the background and run your app with a recipe's ENV: pb daemon start && pb env run -- npm start.

With --json, this command group lists its available commands.

```
pb daemon [--foreground [-- command...]] [flags]
```

### Options

```
      --config string   configuration file
      --foreground      run the Paperboat service in the foreground as a container's main command (Linux)
  -h, --help            help for daemon
      --server string   Paperboat server URL
  -v, --version         version for daemon
```

### Options inherited from parent commands

```
      --json               print machine-readable JSON
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files
* [pb daemon restart](pb_daemon_restart.md)	 - Restart Paperboat's connection and terminals host on this machine
* [pb daemon run](pb_daemon_run.md)	 - Run Paperboat daemon under service supervision
* [pb daemon start](pb_daemon_start.md)	 - Bring this machine online: start Paperboat in the background (undoes pb daemon stop)
* [pb daemon status](pb_daemon_status.md)	 - Show whether Paperboat is running and online on this machine
* [pb daemon stop](pb_daemon_stop.md)	 - Take this machine offline until pb daemon start; the service keeps running

