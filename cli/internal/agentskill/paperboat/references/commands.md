# Running commands

## Commands

`pb exec` needs `--` before the command. It starts in the machine's workspace folder unless you pass `--cwd`.

```sh
pb exec homelab --cwd /srv/app --env NODE_ENV=production -- npm run build
pb exec homelab -- bash -lc 'node --version'
```

- `bash -lc` loads the login profile. Use it when a tool is installed but "not found".
- Always pass `--timeout` for something that may hang. The highest value is 24h.
- Never put a secret in `--env` or in the command. See [ENV and recipes](env-and-recipes.md).
- Nothing can answer a question the command asks. Use its non-interactive flag, such as `apt-get -y`.
- `pb exec homelab --json -- make` prints one JSON event per line instead of plain output.

On Windows name the program, and use PowerShell for anything more:

```sh
pb exec winbox --cwd 'C:\Deploy' -- powershell -NoProfile -Command 'Get-Service | Select-Object -First 5'
```

Run the same thing on several machines with one `pb exec` for each, and report each result by machine name.

## Long jobs

The command ends when `pb exec` ends. For a job that must outlive it, start it in the background on the machine and look
at its log afterwards:

```sh
pb exec homelab -- sh -c 'nohup ./backup.sh > /tmp/backup.log 2>&1 & echo started $!'
pb exec homelab -- tail -n 40 /tmp/backup.log
```

Use the machine's own service manager for something that must survive a restart.

## Terminal sessions

A person's terminals keep running on the machine after they disconnect.

```sh
pb session list homelab --json
```

Closing one ends what runs in it. Only after the person said yes:

```sh
pb session close homelab sess-1234 --yes
```

To give the person a terminal, tell them to run `pb connect homelab`.

`pb recordings list --json` shows recorded terminals. They play after `pb env unlock`, which the person does.

A laptop may fall asleep during a long job. If they agree: `pb machine availability homelab --mode keep-awake`.

## Copying files

| Need | Use |
|---|---|
| An exact path on the machine | `pb scp -r ./site homelab:/srv/` |
| Only what changed, or a large folder | `pb rsync -az --dry-run --delete ./dist/ homelab:/srv/app/` |
| A person should find it | `pb send ./report --to laptop` |
| A person should open it in a browser | `pb share report.pdf --private` |
| Several machines should get it | `pb send app.tar --to tag:ci --to laptop` (`tag:ci+web`: both tags; `all`: every machine) |

- `pb scp` and `pb rsync` take the flags of scp and rsync. Run rsync with `--dry-run` before `--delete`.
- Both need an SSH server on the machine, and rsync on both sides. When pb says SSH is not ready, do not install one
  unasked: send the files, find the folder with `pb exec homelab -- pb inbox path`, and move them to the right place with
  `pb exec homelab -- mv -n` (`Move-Item` in PowerShell on Windows).
- `pb send` puts files in the machine's Paperboat Inbox, not at a path you choose. On that machine `pb inbox path` prints
  the folder. When it goes to somebody else, ask first; they may have to accept it.
