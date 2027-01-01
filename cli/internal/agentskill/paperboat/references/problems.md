# When it fails

Read the message first: pb says what failed and what to do. With `--json` use `error.code`, `error.recovery` and
`error.retryable`. When `error.outcome_uncertain` is true, look at the current state before you try again.

| What you see | What to do |
|---|---|
| `authentication_required`, or "not signed in" | The person runs `pb login`; it opens their browser. You cannot do it for them. |
| `pb: command not found` on this computer | Paperboat is not installed here. Say so; do not install it unasked. |
| The machine is not in `pb ls --json` | It may be in another workspace: `pb team list --json`, then add `--workspace acme`. |
| The machine is offline | Say so. `pb wait homelab --timeout 10m` waits for it. It must be switched on and connected. |
| Not allowed, forbidden, or exit status 125 | Find out what is missing (below), tell the person and stop. |
| "SSH to homelab is not ready" from scp or rsync | Use `pb send` and `pb exec` instead: see Copying files in [Running commands](commands.md). |
| Exit status 255 | No connection; the command did not run. Run `pb status homelab`, then try once more. |
| Exit status 124 | Your `--timeout` ran out and the command was stopped. Check what it left behind. |
| `service_not_running` | `pb daemon start`, then try again. |
| A link does not open | `pb tunnel doctor web` says whether the app, this computer or the address fails. |
| Anything else | `pb doctor --json` lists each problem and its fix. Add a name to check a machine: `pb doctor homelab`. |

## Access refused

```sh
pb policy explain --dst machine:db --action exec
```

This shows what the rules allow. Actions include `terminal`, `exec`, `files`, `managed_ssh` and `private_access`.

Access is given by a person: the machine's owner, or a team owner or admin. Tell the person which machine and which
action is missing. Do not look for a way around it with another machine, account or token, and do not change the policy or
a grant unless the person who may decide asks you to.

For Paperboat's support the person can run `pb bugreport`, which sends a redacted report and prints its reference.

## Do not

- Do not repeat a failed command unchanged more than once.
- Do not run `pb reset`, `pb uninstall`, `pb logout` or `pb doctor --repair` unless the person asks.
