## pb doctor

Check Paperboat connectivity and readiness

### Synopsis

Check this computer, or this computer and one machine you name.

pb doctor only looks: it never starts, restarts or changes anything. --repair
performs the supported local fixes first, then checks: it repairs the installed
host service when it is not serving (this asks for administrator approval; on
Windows a paired computer is always repaired) and starts the background service
if it is not running.

Problems are listed first, each with the one thing to do about it. -v lists
every check. Marks: ✓ ok, ! warning, ✗ failed, ? not checked, … in progress.

Exit status:
  0  healthy: nothing for you to do (a check that could not be run, or an
     update or service start still finishing, is not a problem)
  1  a problem was found (a warning or a failure)
  2  pb doctor could not run, or the arguments are wrong

--json prints one paperboat.doctor/v1 report; needs_action is true when the exit
status is 1.

JSON output is supported with --json.

```
pb doctor [machine] [flags]
```

### Examples

```
  pb doctor
  pb doctor -v
  pb doctor studio --json
  pb doctor --repair
```

### Options

```
  -h, --help      help for doctor
      --json      print JSON
      --repair    repair the Paperboat folders and their ownership, restart the host process and start the service, then check (may ask for administrator approval)
  -v, --verbose   list every check
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb](pb.md)	 - Open Paperboat or connect to an environment terminal

