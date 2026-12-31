## pb

Your machines, terminals, links and files

### Synopsis

Run pb alone in a terminal to see your machines and running sessions, share a port and send files.
In scripts, use the commands below with --json: they never open a menu or ask a question.

pb 3000 shares that port with a link that ends by itself (short for pb tunnel 3000).
pb COMMAND --help explains a command; add --json for a structured version.
Shortcuts and command defaults come from your settings (pb config); flags you type always win and
--no-customization ignores them.

Exit status is 0 on success, 1 when a command fails, 2 for wrong use and 130 when cancelled.
pb exec and the ssh tools return the remote command's exit status instead; pb doctor and pb wait
have their own statuses, named in their help.

```
pb [machine] [new] [flags]
```

### Examples

```
  pb                            open home
  pb ls                         your machines and whether they are online
  pb connect studio             a terminal on studio
  pb 3000                       a link to port 3000 on this computer
  pb send photo.jpg --to studio
  pb exec studio -- uptime
  pb doctor                     what is wrong and how to fix it
```

### Options

```
      --config string                  path to the CLI config file
      --debug                          show the pb versions used by this terminal session
  -h, --help                           help for pb
      --json                           print machine-readable JSON
      --name string                    name for the fresh terminal session
      --no-customization               ignore local shortcuts, command defaults, and TUI preferences
      --record                         record this terminal, or do not open it
      --server string                  paperboat-server base URL override
      --session string                 attach an existing terminal session by name or ID
      --status-bar string              status bar for this attach: auto, on, or off
      --status-bar-fullscreen string   status bar in full-screen applications: hide or show
      --status-bar-theme string        status bar theme: terminal, dark, light, or mono
  -v, --version                        version for pb
      --workspace string               resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb access](pb_access.md)	 - Open a private link or machine port on this computer
* [pb account](pb_account.md)	 - Manage your Paperboat account
* [pb api-token](pb_api-token.md)	 - Create, list and revoke workspace API tokens
* [pb auth](pb_auth.md)	 - Show and manage the signed-in account
* [pb bugreport](pb_bugreport.md)	 - Upload a redacted diagnostic bundle and print its support reference
* [pb completion](pb_completion.md)	 - Generate the autocompletion script for the specified shell
* [pb config](pb_config.md)	 - Change settings, shortcuts and config sync
* [pb connect](pb_connect.md)	 - Open a terminal on a machine
* [pb daemon](pb_daemon.md)	 - Take this machine online or offline and show Paperboat's state
* [pb discover](pb_discover.md)	 - Find hosts on a machine's network to publish
* [pb doctor](pb_doctor.md)	 - Find out what is wrong and repair it
* [pb domain](pb_domain.md)	 - Add your own domains to the workspace
* [pb edge](pb_edge.md)	 - Inspect the regions tunnels are served from
* [pb env](pb_env.md)	 - Set environment variables for your machines or your team
* [pb exec](pb_exec.md)	 - Run one command on a machine
* [pb exit](pb_exit.md)	 - Send browser traffic through one of your machines
* [pb inbox](pb_inbox.md)	 - See files sent to you and answer requests
* [pb install](pb_install.md)	 - Install this executable and its local service
* [pb login](pb_login.md)	 - Add this computer to your account, or sign in again, through browser approval
* [pb logout](pb_logout.md)	 - Sign out on this computer
* [pb ls](pb_ls.md)	 - List your machines (short for pb machine list)
* [pb machine](pb_machine.md)	 - List, add, rename and remove machines
* [pb mcp](pb_mcp.md)	 - Let AI agents use Paperboat on this computer
* [pb new](pb_new.md)	 - Open a fresh terminal on this machine in the current directory
* [pb pair](pb_pair.md)	 - Pair this machine from a recipe token or a one-shot enrollment token
* [pb ping](pb_ping.md)	 - Measure authenticated connectivity to a machine
* [pb policy](pb_policy.md)	 - Read, test and change the workspace access policy
* [pb port](pb_port.md)	 - Set a machine's front desk
* [pb recipe](pb_recipe.md)	 - Create and manage recipes that pair and set up machines
* [pb recordings](pb_recordings.md)	 - List and replay terminal recordings
* [pb relay](pb_relay.md)	 - List the relays your connections may use
* [pb reset](pb_reset.md)	 - Remove the current Paperboat setup before fresh enrollment
* [pb resolve](pb_resolve.md)	 - Resolve a peer machine's loopback address and forwarded ports
* [pb rsync](pb_rsync.md)	 - Run rsync with Paperboat machine resolution
* [pb scp](pb_scp.md)	 - Run scp with Paperboat machine resolution
* [pb send](pb_send.md)	 - Send files or folders to a machine's Paperboat Inbox
* [pb service](pb_service.md)	 - Publish Services: names for ports and LAN hosts of a machine
* [pb session](pb_session.md)	 - List, reopen, share and close terminal sessions
* [pb set](pb_set.md)	 - Change which account uses Paperboat on this computer (administrator)
* [pb setup](pb_setup.md)	 - Set up this machine for Paperboat
* [pb sftp](pb_sftp.md)	 - Run sftp with Paperboat machine resolution
* [pb share](pb_share.md)	 - Make one web link to files and folders
* [pb ssh](pb_ssh.md)	 - Connect to a machine with OpenSSH
* [pb status](pb_status.md)	 - Show whether this computer or a machine is online
* [pb switch](pb_switch.md)	 - Switch the active Personal or team workspace
* [pb team](pb_team.md)	 - Manage teams, members and permissions
* [pb trust](pb_trust.md)	 - Set up browser HTTPS for local services (shows the certificate prompt again)
* [pb tunnel](pb_tunnel.md)	 - Share a local app, and manage every link you made
* [pb uninstall](pb_uninstall.md)	 - Completely remove Paperboat from this machine
* [pb update](pb_update.md)	 - Update pb to the version your server runs
* [pb version](pb_version.md)	 - Print the pb version
* [pb wait](pb_wait.md)	 - Wait for a machine readiness condition
* [pb wake](pb_wake.md)	 - Wake a published LAN host with Wake-on-LAN
* [pb whois](pb_whois.md)	 - Show who is connecting to an app on this machine

