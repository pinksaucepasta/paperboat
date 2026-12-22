package main

import (
	"strings"

	"github.com/spf13/cobra"
)

// Keep the command reference attached to the command tree: Cobra uses the
// same descriptions for --help, Markdown, and man pages.
func enrichCommandHelp(root *cobra.Command) {
	var visit func(*cobra.Command)
	visit = func(command *cobra.Command) {
		path := command.CommandPath()
		text, hasText := lookupHelpText(path)
		if hasText {
			command.Example = strings.Trim(text.Example, "\n")
		}
		if hasText && text.Long != "" {
			command.Long = strings.TrimSpace(text.Long)
		} else if detail, ok := commandHelpDetails[path]; ok && len(strings.Fields(command.Long)) < 70 {
			long := command.Long
			if long == "" {
				long = command.Short
			}
			if long != "" {
				long += "\n\n"
			}
			long += detail
			if context := commandHelpContext(path); context != "" {
				long += "\n\n" + context
			}
			command.Long = long
		}
		for _, child := range command.Commands() {
			visit(child)
		}
	}
	visit(root)
}

func commandHelpContext(path string) string {
	longest := ""
	for prefix := range commandHelpTopics {
		if path != prefix && strings.HasPrefix(path, prefix+" ") && len(prefix) > len(longest) {
			longest = prefix
		}
	}
	return commandHelpTopics[longest]
}

var commandHelpTopics = map[string]string{
	"pb auth":              "Sign-in credentials are stored in the selected local profile for its configured Paperboat server. Account commands use that profile; a missing or rejected session must be repaired with pb auth login before protected resources can be used.",
	"pb config":            "Configuration commands distinguish local CLI settings from synchronized repository content. Inspect current state before changing it; synchronization reports conflicts instead of silently overwriting one side. The --json option provides structured output for scripts where supported.",
	"pb config conflict":   "Conflicts identify exact paths whose local and repository versions cannot be merged automatically. Review the affected path before choosing a side; resolution records a deliberate decision for the next synchronization step.",
	"pb config customize":  "Customization is local to this CLI installation. It can change shortcuts, command defaults, and terminal appearance without changing account credentials or remote resources. Validate or explain preferences before applying an unfamiliar document.",
	"pb config status-bar": "The status bar is rendered by the interactive terminal client. Preferences affect local presentation and do not change remote sessions. Use preview to inspect the result before relying on a theme or width setting.",
	"pb daemon":            "start, stop, restart and status act on this computer's one Paperboat service, paperboatd, which runs as root (LocalSystem on Windows) and starts Paperboat's host as the login user. pb daemon --foreground and pb daemon run are the processes themselves, for a container or service supervision.",
	"pb env":               "Values are encrypted on your computer before they are sent; Paperboat stores only the encrypted form, and no command prints a value.",
	"pb env team":          "A team's variables are encrypted with a key that only the members you give it to hold.",
	"pb service":           "A Service gives a port of a machine, or a host on its network, a name of its own. Publishing grants nobody access: only you reach it until a policy rule allows others.",
	"pb session":           "Terminal sessions persist independently of a single connection and can be reattached after a disconnect. Sharing grants explicit access to a named session. Closing, deleting, and removing a participant have different effects; inspect the selected session before acting.",
	"pb team":              "Teams use explicit membership and resource grants. Membership alone does not grant machine use, ENV values, previews, or tunnels. Mutations use the current team generation to reject stale edits; read pb team get before retrying a conflicting change.",
	"pb team machine":      "A personal machine can be shared with a team while ownership stays personal, or explicitly transferred to team ownership and back to the personal account that enrolled it. Sharing and capability grants are separate decisions. Removing a team-owned machine revokes its enrollment; unsharing a personal machine withdraws that team's access.",
	"pb tunnel domain":     "Hostnames come from the workspace's verified domains (pb domain). A hostname is one label under a domain, or the domain itself; the domain's verification and certificate cover it.",
	"pb update":            "Updates use signed release metadata and preserve artifact authenticity and rollback protection. Check inspects an available release; status reports the installed updater state. A failed update should leave the known installation usable and report a recovery action.",
}

var commandHelpDetails = map[string]string{
	"pb config repository":                    "Connect a Git repository to your account, inspect registered repositories, and configure authentication separately on this machine. Connecting a repository does not select local files; define explicit machine path rules before enabling synchronization.",
	"pb config repository connect":            "Check, then register an HTTPS, HTTP, SSH URL or absolute local Git path without embedded credentials. The repository is read first: it must have the branch with a commit, and a .paperboat/config-sync.jsonc on it, if present, must be valid. HTTP(S) and local repositories are read anonymously unless --credentials-file gives a profile (required for SSH); that profile is then saved on this machine. Use --name and --branch to select its display name and branch.",
	"pb config repository list":               "List the connected repositories available to your signed-in account, including their stable IDs, display names, and providers. Use the stable repository ID when names are ambiguous or when scripting later configuration commands.",
	"pb config repository credentials":        "Set or remove a private authentication profile for a custom Git repository on this machine. Profiles remain local to the machine and are configured independently from repository registration and the paths selected for synchronization.",
	"pb config repository credentials set":    "Resolve a custom Git repository by ID or name and read its authentication profile from --file. Use --file - for stdin. The profile is validated and stored privately on this machine for repository access.",
	"pb config repository credentials remove": "Resolve a custom Git repository by ID or name and remove this machine's saved authentication profile. The repository registration and its content remain available; configure another profile before operations that require private repository authentication.",
	"pb config sync":                          "Inspect, initialize, validate, or apply this machine's authoritative configuration file. The file defines repository choices and explicit path rules. Validate the effective configuration before applying a confirmed change to the enrolled machine's synchronization assignment.",
	"pb config sync path":                     "Print the authoritative local machine configuration path so you can edit or inspect the source file. This command only resolves the location; it does not create a file or change the machine's synchronization assignment.",
	"pb config sync init":                     "Create a protected empty machine configuration at its authoritative local path. An existing file is preserved and reported as an error. Edit the created file to define repository choices and explicit synchronization path rules.",
	"pb config sync validate":                 "Read this machine's configuration, resolve its repositories and explicit mapped paths, and preview the safe effective synchronization projection. Use --repository for initial repository selection. Validation does not apply a new machine assignment or start synchronization.",
	"pb config sync apply":                    "Read and resolve the machine configuration, preview its effective assignment, then apply the reviewed revision. It asks before changing anything; pass --yes to skip the question, and without a terminal the command needs --yes. Synced files are plaintext in Git, and prior content remains in repository history.",
	"pb approve":                              "Approve an exact peer machine ID for local access. Inspect the ID before approving an unfamiliar peer. Withdrawing a machine is `pb machine revoke`, which asks for confirmation; pb approve never revokes.",
	"pb auth":                                 "Use login for browser approval on any device, switch for Personal/team workspace selection, status to inspect the active profile, and logout to revoke it. Installation tokens remain part of machine setup, not interactive login.",
	"pb auth login":                           "Print an approval link and open it when a browser is available. Sign in through WorkOS on this or another device, choose the workspace and explicitly approve; a computer that is not on your account yet is added to that workspace. No local callback listener or copied token is needed. Interrupted attempts resume securely; the existing account remains active until replacement succeeds.",
	"pb login":                                "Alias for pb auth login. Open an approval link (printed with a code when this computer has no browser) on any device, sign in, choose the workspace and approve. A computer that is not on your account yet is added to the chosen workspace; one that already is only signs in again. Use --workspace to preselect the workspace. On a computer that is already added and signed in, login says where it stands; --fresh removes this computer's local setup and its machine record, then adds it again. When this computer's machine record was removed from the account, login adds it back as a new machine after you approve (same account only).",
	"pb auth switch":                          "Alias for pb switch. Select Personal or an available team for resource discovery and new operations. The selection is scoped to the signed-in account and server; running terminals, previews and tunnels keep their existing ownership.",
	"pb auth logout":                          "Revoke the current client session at the server and remove its local credential. If server cancellation cannot complete, the command reports the pending state so revocation can be retried.",
	"pb auth status":                          "Report the active account and session for the configured server. Use this before an account-scoped operation to check which identity the CLI will use.",
	"pb completion":                           "Choose bash, fish, powershell, or zsh to print that shell's completion script to standard output. Follow the selected subcommand's installation instructions; generating a script does not modify your shell configuration.",
	"pb config":                               "Show local configuration and synchronization commands. Use show for effective values, path for the active file, and status for repository synchronization. Interactive terminals open local config controls.",
	"pb config approve":                       "Approve the pull revision currently under review for the selected environment. This applies the reviewed revision; it does not approve an unrelated later repository change.",
	"pb config conflict":                      "List current path conflicts and inspect one with show. Edit the file on the machine if needed, then resolve the exact current path by choosing the machine or repository version.",
	"pb config conflict list":                 "List unresolved paths for one environment or across assigned environments. Each entry identifies the path that needs review before synchronization can continue.",
	"pb config conflict resolve":              "Resolve one exact path with --keep to select the machine or repository version. Edit the file on the machine first if needed; the chosen direction is recorded for the next synchronization step.",
	"pb config conflict show":                 "Display the path, reason and current status for one environment conflict. Edit the file on the machine if needed, then choose which version to keep with resolve.",
	"pb config customize explain":             "Expand the supplied command arguments using the current local shortcuts and defaults without running the result. Place arguments after -- so they are interpreted as the proposed command.",
	"pb config customize import":              "Validate the JSON preferences document, then replace local customization with its contents. A failed validation leaves the current preferences in place.",
	"pb config customize path":                "Print the location of the local customization document. Use this path when editing or backing up preferences outside the CLI.",
	"pb config customize reset":               "Remove local shortcuts, command defaults, and appearance choices. This preserves sign-in credentials, configured server, and remote resource state; the confirmation asks before the reset.",
	"pb config customize show":                "Show the effective local preference document, including current shortcuts and appearance settings. The command does not execute any customized command.",
	"pb config customize validate":            "Check the current preference document for invalid keys, values, and command expansions. Validation does not execute a shortcut or change preferences.",
	"pb config force":                         "Force one pull or push direction for the named environment, optionally limited to a path. This bypasses the normal conflict choice for that scope; the confirmation names the direction.",
	"pb config path":                          "Print the active CLI configuration file path. The result identifies local settings, not a synchronized repository or ENV vault file.",
	"pb config show":                          "Show effective local configuration after defaults and file settings are applied. Credentials and ENV secret values are not included in this output.",
	"pb config status":                        "Report synchronization state and any pending review or conflict for one environment or all assignments. Use this before approving or forcing a direction.",
	"pb config status-bar":                    "Inspect, set, preview, or reset local status-bar preferences. These settings affect interactive terminal display and do not modify remote shell state.",
	"pb config status-bar preview":            "Render the current status bar at the requested width without opening a remote session. Use it to check truncation and theme choices before connecting.",
	"pb config status-bar reset":              "Restore the built-in status-bar preferences. This only changes local presentation and leaves account, terminal sessions, and remote configuration intact.",
	"pb config status-bar set":                "Set one status-bar preference by key and value. Preview the result before using it in a full-screen terminal application.",
	"pb config status-bar show":               "Show the effective status-bar settings, including defaults and local overrides. This is read-only and does not attach to a session.",
	"pb config team-default-adopt":            "Adopt the selected team's default pull repository for this account using its provider access. Adoption is explicit; personal machine assignments still take precedence.",
	"pb config team-default-set":              "Set a team's default pull repository for members who explicitly adopt it. This changes the team default, not every member's current local assignment.",
	"pb config team-default-unadopt":          "Stop this account inheriting the default it adopted from the named team. Personal machine assignments, the team's default, and other members' choices remain unchanged.",
	"pb config unassign":                      "Remove a repository assignment from the selected environment. The repository and its content remain; the confirmation names the local synchronization change.",
	"pb config unset":                         "Remove the supported local server setting so the built-in or surrounding configuration applies. This does not revoke the current account session.",
	"pb daemon":                               "Take this machine online (start) or offline (stop), restart Paperboat's host, or show the Paperboat service's state. The computer's Paperboat user runs these directly; an administrator runs them with sudo (or from an administrator terminal on Windows). In a Linux container without systemd, pb daemon --foreground is the container's main command: it enrolls the machine on its first start from PAPERBOAT_ENROLLMENT_CREDENTIAL (a token from pb machine add), keeps the enrollment in the state volume so a restart needs no token, runs the Paperboat service as an unprivileged runtime user and stops cleanly on SIGTERM. To start it in the background and run your app with a recipe's ENV: pb daemon start && pb env run -- npm start.",
	"pb daemon run":                           "Run the endpoint daemon in the foreground for service supervision. It remains active until stopped and uses the selected local configuration and server; use pb daemon start and stop for ordinary lifecycle control.",
	"pb domain":                               "Add domains you control to the active workspace once, then use any name one level under a verified domain for tunnels and previews (--domain). Team domains are added and removed by owners and admins.",
	"pb domain verify":                        "Ask the server to check the domain's DNS now and wait (up to --timeout) until it is verified and its certificate is issued, or show why not.",
	"pb env grants":                           "An owner or admin gives you a team's key with pb env team grant. pb env unlock accepts it by itself; sync does it without unlocking again.",
	"pb env grants sync":                      "Takes the team keys waiting for this account, so the team's variables reach your machines. Your variables must be unlocked on this machine.",
	"pb env host":                             "Machines receive variables by themselves. Use show when a value you set does not appear on one.",
	"pb env host show":                        "PUBLISHED means the variables were sent, encrypted for this machine; APPLIED means the machine reported using them. Use --machine for another of your machines.",
	"pb env rotate":                           "Encrypts every variable again with a new key, for example after losing a computer that had them unlocked. Your password and recovery code stay the same.",
	"pb env rotate cancel":                    "Drops a key replacement that was interrupted before it finished, so you can start again. A finished one cannot be undone.",
	"pb env team":                             "The owner turns team variables on once with create, then gives each member the key with grant. Set them with pb env set <name> --team.",
	"pb env team create":                      "Only the team's owner can do this. Afterwards set variables with pb env set <name> --team, and give each member the key with pb env team grant.",
	"pb env team grant":                       "The member also needs permission to read the team's variables (Environment, Settings in the console). They get the key the next time they unlock.",
	"pb env team reset":                       "For when nobody has the key any more. Every variable set for the team is deleted for good; variables members set for themselves stay.",
	"pb env team revoke":                      "Removing someone from the team already ends their access; use this to also lock out a copy of the key they may have kept. --total-loss deletes the variables instead of keeping them.",
	"pb env team rotate":                      "Encrypts the team's variables again with a new key and gives it to every member who has access now. Nothing changes for them.",
	"pb env init":                             "Choose a password; it encrypts your variables and never leaves this computer. Without a recovery code a forgotten password means the variables are lost, so pass --recovery-file to save one in a new file.",
	"pb env lock":                             "Removes the unlocked keys from this machine's memory or keychain. Machines keep the values they already have; pb env unlock opens your variables again.",
	"pb env password":                         "Your variables must be unlocked on this machine. The recovery code keeps working, and other machines ask for the new password the next time you unlock there.",
	"pb env recover":                          "Asks for the recovery code you saved, then for a new password. The old code stops working; the new one is saved in the file you name with --recovery-file.",
	"pb env recovery":                         "--recovery-file makes a new code and saves it in that file; an older code stops working. --disable turns it off: a forgotten password then means your variables are lost.",
	"pb env remove":                           "For a machine you no longer unlock variables on. Your variables, your other machines and your account are not changed.",
	"pb env reset":                            "Deletes every variable you set, for all your machines and for single ones, and the team keys you hold; ask a team admin for those again. Use pb env recover instead if you still have the recovery code.",
	"pb env resume":                           "Run this when a command says a change is still pending, for example after losing the connection. It sends exactly what was left and updates machines that are still waiting.",
	"pb env unlock":                           "Asks for the password, or reads it with --password-stdin or --password-file. The keys stay in this computer's keychain; on Linux without one they stay in memory for 15 minutes, and a restart locks them. Team keys waiting for you are accepted.",
	"pb environments":                         "List enrolled machines available to this account as terminal environments. Use the displayed name or ID with pb connect; visibility does not imply a machine is ready.",
	"pb install":                              "Install this executable and its local background service on the current machine. It installs the one system pb at /usr/lib/paperboat/pb on Linux and under /Library/Application Support/Paperboat/bin on macOS, linked from /usr/local/bin/pb; use pb daemon status after installation to inspect the supervised daemon.",
	"pb logout":                               "Revoke and remove the current CLI client session. This top-level command has the same account effect as pb auth logout and reports any pending server revocation.",
	"pb pair":                                 "Pair from a recipe token (the argument, or PB_RECIPE in the environment): the machine joins as the recipe says (tags, reach, ENV, config, preview, tunnel) with no prompt, and running it again on a paired machine does nothing. Or enroll with a one-shot token from the dashboard Add machine command or pb machine add, optionally reading it from a private file. pb login is the way to add a computer with browser approval. Name, shell, and state-root options target the local installation; enrollment binds a new machine identity to the account.",
	"pb preview delete":                       "End the selected temporary preview and its published access. This command currently performs the same stop operation as pb preview stop; use status first if you need its current state.",
	"pb reset":                                "Remove the current local Paperboat setup. It asks once in a terminal; --yes skips the question (required without a terminal). With --enrollment-token-file the computer is added again afterwards. Use uninstall for a complete local removal.",
	"pb resolve":                              "Ask the local daemon to resolve a peer machine query into authorized address, forwarding, and tag information. The IP is the address this computer's ports for that machine listen on: connect any TCP or UDP app (a database, SSH, a game server) to that IP and port. Machine names resolve to the local web gateway and reach HTTP, HTTPS and WebSocket only. This reports locally known peer state; it does not approve a new machine.",
	"pb service":                              "Publish and manage Services: names for ports and LAN hosts of a machine. Use publish, ls, rename and unpublish; ports adds or removes ports, and hosts lists what a published network contains.",
	"pb set":                                  "Change which local account uses Paperboat on this computer (administrator only). The Paperboat service stops its host and terminals, hands the state directory to the named account, records it in the install record and starts again as that account. Run it with sudo, or from an administrator terminal on Windows.",
	"pb daemon restart":                       "Restart Paperboat's host on this machine: the Paperboat service stops and starts the process that runs connections, exec, files and tunnels as this computer's login user. Terminals survive the restart. The service itself keeps running; inspect pb daemon status afterward.",
	"pb daemon start":                         "Bring this machine online and undo pb daemon stop: Paperboat starts its host, so the machine shows Online and accepts remote exec, terminal and SSH. It returns once the host is ready and, on a machine paired from a recipe, the recipe's ENV is loaded. Where Paperboat is installed as a service (systemd, launchd, the Windows service) it also starts that service when it is stopped; in a container without an init it starts pb daemon --foreground detached, for example pb daemon start && pb env run -- npm start. Does nothing when Paperboat already runs.",
	"pb daemon status":                        "Ask the Paperboat service whether it runs, whether this machine is online or \"offline (stopped by owner)\" after pb daemon stop, whether its host is ready, and which account uses Paperboat here. Any local account may ask; pb status and pb doctor say more about connectivity.",
	"pb daemon stop":                          "Take this machine offline, like tailscale down: the Paperboat service stops its host, so the machine shows Offline and remote exec, terminal and SSH to it fail. It stays offline, across reboots too, until pb daemon start. The service keeps running and nothing is uninstalled; pb uninstall removes Paperboat. Only the login user or an administrator can stop or start it.",
	"pb session":                              "List, attach, rename, close, or delete durable terminal sessions, and manage exact session sharing. Use --all only on commands that expose it and inspect the affected environment first.",
	"pb session attach":                       "Choose a durable session for an environment and attach the local terminal. If several sessions exist, select the exact one; status-bar options affect only this terminal presentation.",
	"pb session close":                        "Close one selected terminal session or every applicable session with --all. Closing ends the remote process and deletes its recent output; the closed record remains temporarily. It asks before changing anything; pass --yes to skip the question, and without a terminal the command needs --yes.",
	"pb session delete":                       "Delete a closed non-default terminal session record, or use --all for all such records in the environment. Close a running terminal first. It asks before deleting; pass --yes to skip the question, and without a terminal the command needs --yes.",
	"pb session join":                         "Join an explicitly shared terminal by session ID. Your viewer or interactive role comes from the owner's grant; joining does not create a new ownership session.",
	"pb session list":                         "Without a machine, list the sessions on every machine of the workspace (the same list on every computer); with one, only that machine's. Shows the automatic application title or foreground process and current directory where observed. “Started in” labels the launch directory when current metadata is unavailable. --wide adds the session ID; choose an exact session ID for attach, rename, close, or sharing.",
	"pb session participants":                 "Show current participants and sharing grants for one session. Use this to review access before removing a teammate or ending sharing.",
	"pb session remove":                       "Remove one teammate from a session, including access that came through an all-team grant. The owner's session remains active for other authorized participants.",
	"pb session rename":                       "Change the display name of one durable session. This is an identity label, not a bulk rename; the default session cannot be renamed.",
	"pb session share":                        "Grant a named teammate or team viewer or interactive access to one exact session. --all selects the all-team audience; --role controls whether the recipient can type.",
	"pb session shared":                       "List sessions you own and sessions explicitly shared with you. This inventory shows access, not a blanket right to all sessions in a team environment.",
	"pb session unshare":                      "End sharing for one session while preserving the owner's terminal and history. Existing participants lose the shared grant according to the resulting authorization state.",
	"pb ssh":                                  "Connect to an enrolled machine through OpenSSH using Paperboat resolution. Optional arguments after -- go to OpenSSH; the command preserves SSH host-key verification and reports identity changes for deliberate approval.",
	"pb ssh doctor":                           "Check the selected machine's managed SSH configuration and local integration. It reports actionable findings without approving a changed host identity. On Windows it also says when Git would use its own ssh, which cannot use the Paperboat agent, and the one command that points Git at the built-in OpenSSH: git config --global core.sshCommand C:/Windows/System32/OpenSSH/ssh.exe.",
	"pb team activity":                        "Events are kept for the plan's retention period (Team 365 days); export them with pb team activity export.",
	"pb team machine":                         "Share personal machines, grant exact capabilities, or transfer ownership to a team. Team membership alone never grants terminal, SSH, or file access to a machine.",
	"pb team machine grant":                   "Set the complete machine capability list for one member or all members at the expected team generation. --active can withdraw a grant; omitted capabilities are not implied.",
	"pb tunnel domain":                        "Serve a durable tunnel at your own hostnames. A hostname must be one level under a verified workspace domain (pb domain add); it needs no DNS step of its own.",
	"pb uninstall":                            "Remove Paperboat services, binaries, credentials, configuration, and runtime state. It asks once in a terminal; --yes skips the question (required without a terminal). An Inbox that holds received files is kept, and uninstall names it; an empty Inbox is removed. Inspect retained account resources separately. On Windows, when Paperboat installed Microsoft OpenSSH during pairing, it is kept and one line says so: \"Kept OpenSSH (C:\\Program Files\\OpenSSH): other programs may use it. Remove it from Settings → Apps if you don't need it.\" (JSON: openssh_kept and openssh_path).",
	"pb update":                               "Ask the Paperboat service to find, verify and install the signed Paperboat release now; it confirms the new version is healthy and rolls back if not. pb update status shows the installed version, the last update and the schedule; pb update settings changes the schedule. --from PATH installs from a local file (never a URL) and needs an administrator; root must own the file and no other account may write it. An official .pb-update bundle (pb update bundle) is verified by its signed release metadata, like a download, and a release its publisher paused or withdrew is refused. A plain pb build has no such proof: on Linux and macOS it is trusted only because of that ownership, and Windows also checks its signature. With --from, --force also installs a release or build that is not newer or, on Windows, an unsigned build; it never skips a bundle's signed checks.",
	"pb update bundle":                        "Save the official release for this platform together with its existing signed metadata to a new .pb-update file. Transfer that file to an offline machine and install with pb update --from. The receiver verifies signatures, expiration, artifact integrity and its retained rollback floors; no extra release asset is published. An interrupted signed update must finish its online recovery before offline installation.",
	"pb update check":                         "Check trusted signed release metadata for a newer compatible artifact without installing it. The result can report availability and trust errors separately from installed state.",
	"pb update status":                        "Show the installed release and updater state, including any pending or failed transition. This reads local update state rather than downloading and installing a new release.",
}
