## pb team create

Create a team

### Synopsis

Create a team. The command prints a Checkout link, opens it in a
browser when it can, and then waits until payment completes and the team exists. The owner uses
one of the seats. Use --name for the name people see, such as "Acme Inc" (default: the team ID).

Paying needs your agreement to the no-refund terms: without --accept-terms the command prints
them and stops. Add --accept-terms to agree and continue.

Use --no-wait to print the link and return. Ctrl+C or --wait-timeout stops only the waiting; the
team is still created once you pay, and pb team get shows it. Running the same command again
reuses the same order instead of billing twice.

On a server with its own accounts there is nothing to buy: the team is created at once, and
--seats, --interval, --accept-terms, --no-wait and --wait-timeout are refused.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team create <team> [flags]
```

### Examples

```
  pb team create acme --name "Acme Inc" --seats 5 --accept-terms
  pb team create acme --seats 5 --interval year --no-wait --accept-terms
  pb team create acme --json
```

### Options

```
      --accept-terms            agree to the no-refund terms the command prints; required to pay
  -h, --help                    help for create
      --interval string         billing interval: month or year (default "month")
      --json                    print canonical JSON
      --name string             the name people see, such as "Acme Inc" (default: the team ID)
      --no-wait                 print the Checkout link and return without waiting for payment
      --seats int               seats to buy, including the owner's (default 1)
      --wait-timeout duration   how long to wait for payment before returning (default 15m0s)
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

