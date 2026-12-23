# pb command reference

Generated from the public CLI command definitions. Do not edit individual pages; run `make cli-docs` after updating command help.

Read the [CLI guide](../cli.md) for interactive use, scripting, installation of man pages, and recovery.

| Command | Description |
| --- | --- |
| [pb](pb.md) | Your machines, terminals, links and files |
| [pb access](pb_access.md) | Open a private link or machine port on this computer |
| [pb access machine](pb_access_machine.md) | Forward a local port to an authorized machine service |
| [pb access tunnel](pb_access_tunnel.md) | Open private TCP access to a private tunnel route |
| [pb account](pb_account.md) | Manage your Paperboat account |
| [pb account bucket](pb_account_bucket.md) | Your own S3-compatible bucket (servers without plans) |
| [pb account bucket get](pb_account_bucket_get.md) | Show your bucket and its uses |
| [pb account bucket remove](pb_account_bucket_remove.md) | Disconnect your bucket |
| [pb account bucket set](pb_account_bucket_set.md) | Connect or change your bucket |
| [pb account delete](pb_account_delete.md) | Show where to delete your Paperboat account |
| [pb api-token](pb_api-token.md) | Create, list and revoke workspace API tokens |
| [pb api-token create](pb_api-token_create.md) | Create an API token and print its secret once |
| [pb api-token list](pb_api-token_list.md) | List API tokens |
| [pb api-token revoke](pb_api-token_revoke.md) | Revoke an API token |
| [pb auth](pb_auth.md) | Sign in, sign out and switch accounts |
| [pb auth login](pb_auth_login.md) | Add this computer to your account, or sign in again, through browser approval |
| [pb auth logout](pb_auth_logout.md) | Sign out on this computer |
| [pb auth status](pb_auth_status.md) | Show the active Paperboat account |
| [pb auth switch](pb_auth_switch.md) | Switch the active Personal or team workspace |
| [pb bugreport](pb_bugreport.md) | Upload a redacted diagnostic bundle and print its support reference |
| [pb completion](pb_completion.md) | Generate the autocompletion script for the specified shell |
| [pb completion bash](pb_completion_bash.md) | Generate the autocompletion script for bash |
| [pb completion fish](pb_completion_fish.md) | Generate the autocompletion script for fish |
| [pb completion powershell](pb_completion_powershell.md) | Generate the autocompletion script for powershell |
| [pb completion zsh](pb_completion_zsh.md) | Generate the autocompletion script for zsh |
| [pb config](pb_config.md) | Change settings, shortcuts and config sync |
| [pb config approve](pb_config_approve.md) | Approve the currently reviewed pull revision |
| [pb config conflict](pb_config_conflict.md) | Inspect and resolve configuration conflicts |
| [pb config conflict list](pb_config_conflict_list.md) | List current path conflicts |
| [pb config conflict resolve](pb_config_conflict_resolve.md) | Choose the machine or repository version |
| [pb config conflict show](pb_config_conflict_show.md) | Show a current path conflict |
| [pb config customize](pb_config_customize.md) | Customize local shortcuts, command defaults, and TUI appearance |
| [pb config customize explain](pb_config_customize_explain.md) | Show command expansion without executing it |
| [pb config customize import](pb_config_customize_import.md) | Validate and replace local preferences from a JSON file |
| [pb config customize path](pb_config_customize_path.md) | Print the local preference file path |
| [pb config customize reset](pb_config_customize_reset.md) | Reset only local CLI preferences; keep account and connection settings |
| [pb config customize show](pb_config_customize_show.md) | Show the local preference document |
| [pb config customize validate](pb_config_customize_validate.md) | Validate preferences without executing any action |
| [pb config force](pb_config_force.md) | Force a scoped configuration direction |
| [pb config local-access](pb_config_local-access.md) | Show the domains of private addresses |
| [pb config local-access show](pb_config_local-access_show.md) | Show the domains of private addresses |
| [pb config path](pb_config_path.md) | Print the config file path |
| [pb config repository](pb_config_repository.md) | Connect custom Git repositories and manage machine credentials |
| [pb config repository connect](pb_config_repository_connect.md) | Check and connect an HTTPS, SSH, or local Git repository |
| [pb config repository credentials](pb_config_repository_credentials.md) | Store credentials privately on this machine |
| [pb config repository credentials remove](pb_config_repository_credentials_remove.md) | Remove this machine's saved repository credentials |
| [pb config repository credentials set](pb_config_repository_credentials_set.md) | Read a credential profile from a private JSON file or stdin |
| [pb config repository list](pb_config_repository_list.md) | List connected repositories |
| [pb config set](pb_config_set.md) | Set a local configuration value |
| [pb config show](pb_config_show.md) | Print the effective config |
| [pb config status](pb_config_status.md) | Show configuration synchronization status |
| [pb config status-bar](pb_config_status-bar.md) | Configure the interactive terminal status bar |
| [pb config status-bar preview](pb_config_status-bar_preview.md) | Preview the configured status bar |
| [pb config status-bar reset](pb_config_status-bar_reset.md) | Restore status-bar defaults |
| [pb config status-bar set](pb_config_status-bar_set.md) | Set a status-bar preference |
| [pb config status-bar show](pb_config_status-bar_show.md) | Show the effective status-bar configuration |
| [pb config sync](pb_config_sync.md) | Validate and apply this machine's configuration file |
| [pb config sync apply](pb_config_sync_apply.md) | Apply the reviewed file configuration to this machine |
| [pb config sync init](pb_config_sync_init.md) | Create an empty machine configuration without overwriting existing files |
| [pb config sync path](pb_config_sync_path.md) | Show the authoritative machine configuration path |
| [pb config sync schema](pb_config_sync_schema.md) | Print the config sync file JSON Schema |
| [pb config sync validate](pb_config_sync_validate.md) | Review the effective file configuration on this machine |
| [pb config team-default-adopt](pb_config_team-default-adopt.md) | Adopt a team default using your provider access |
| [pb config team-default-set](pb_config_team-default-set.md) | Set a team's default pull repository |
| [pb config team-default-unadopt](pb_config_team-default-unadopt.md) | Stop inheriting a team configuration default |
| [pb config unassign](pb_config_unassign.md) | Remove a config repository assignment |
| [pb config unset](pb_config_unset.md) | Remove a local configuration value |
| [pb connect](pb_connect.md) | Open a terminal on a machine |
| [pb daemon](pb_daemon.md) | Take this machine online or offline and show Paperboat's state |
| [pb daemon restart](pb_daemon_restart.md) | Restart Paperboat's connection and terminals host on this machine |
| [pb daemon run](pb_daemon_run.md) | Run Paperboat daemon under service supervision |
| [pb daemon start](pb_daemon_start.md) | Bring this machine online: start Paperboat in the background (undoes pb daemon stop) |
| [pb daemon status](pb_daemon_status.md) | Show whether Paperboat is running and online on this machine |
| [pb daemon stop](pb_daemon_stop.md) | Take this machine offline until pb daemon start; the service keeps running |
| [pb discover](pb_discover.md) | Find hosts on a machine's network to publish |
| [pb doctor](pb_doctor.md) | Find out what is wrong and repair it |
| [pb domain](pb_domain.md) | Add your own domains to the workspace |
| [pb domain add](pb_domain_add.md) | Add a domain and show its DNS records |
| [pb domain list](pb_domain_list.md) | List the workspace's domains |
| [pb domain remove](pb_domain_remove.md) | Remove a domain no tunnel uses |
| [pb domain show](pb_domain_show.md) | Show a domain's DNS records, status and uses |
| [pb domain verify](pb_domain_verify.md) | Check a domain's DNS now and wait until it is verified |
| [pb edge](pb_edge.md) | Inspect the regions tunnels are served from |
| [pb edge list](pb_edge_list.md) | List the regions tunnels are served from |
| [pb env](pb_env.md) | Set environment variables for your machines or your team |
| [pb env grants](pb_env_grants.md) | Accept team keys other members gave you |
| [pb env grants sync](pb_env_grants_sync.md) | Accept team keys now (pb env unlock does it too) |
| [pb env hook](pb_env_hook.md) | Load ENV in plain ssh and VS Code shells through a shell startup hook |
| [pb env host](pb_env_host.md) | Check whether a machine has received its variables |
| [pb env host show](pb_env_host_show.md) | Show whether a machine has received its variables |
| [pb env import](pb_env_import.md) | Set every variable in a .env file |
| [pb env init](pb_env_init.md) | Set up variables: choose the password that encrypts them |
| [pb env list](pb_env_list.md) | List variables and who each is set for |
| [pb env load](pb_env_load.md) | Load your workspace ENV into the current shell |
| [pb env lock](pb_env_lock.md) | Lock your variables on this machine |
| [pb env names](pb_env_names.md) | List the names of the ENV variables commands on this machine receive (never values) |
| [pb env names access](pb_env_names_access.md) | Show or set whether commands on machines can list ENV names in this workspace |
| [pb env password](pb_env_password.md) | Change the password that unlocks your variables |
| [pb env recover](pb_env_recover.md) | Forgot the password: use the recovery code to set a new one |
| [pb env recovery](pb_env_recovery.md) | Create, replace or turn off the recovery code |
| [pb env remove](pb_env_remove.md) | Forget your variables' keys on this machine |
| [pb env reset](pb_env_reset.md) | Lost password and recovery code: delete your variables and start over |
| [pb env resume](pb_env_resume.md) | Finish a change that was interrupted |
| [pb env rotate](pb_env_rotate.md) | Replace your encryption key; your variables stay |
| [pb env rotate cancel](pb_env_rotate_cancel.md) | Cancel an unfinished key replacement |
| [pb env run](pb_env_run.md) | Run a command with your workspace ENV in its environment |
| [pb env set](pb_env_set.md) | Set a variable; the value is typed hidden or read from stdin or a file |
| [pb env team](pb_env_team.md) | Share a team's variables: give members the key, replace it, start over |
| [pb env team create](pb_env_team_create.md) | Turn on shared variables for a team (its owner, once) |
| [pb env team grant](pb_env_team_grant.md) | Give a member the team's key, so they can use its variables |
| [pb env team reset](pb_env_team_reset.md) | Delete every team variable and start again with a new key |
| [pb env team revoke](pb_env_team_revoke.md) | Replace the team's key and leave some members out |
| [pb env team rotate](pb_env_team_rotate.md) | Replace the team's key; its variables stay |
| [pb env unlock](pb_env_unlock.md) | Unlock your variables on this machine |
| [pb env unset](pb_env_unset.md) | Remove a variable |
| [pb env vault](pb_env_vault.md) | Manage vaults: sets of variables for machines made from a recipe |
| [pb env vault create](pb_env_vault_create.md) | Create a vault |
| [pb env vault delete](pb_env_vault_delete.md) | Delete a vault and its variables |
| [pb env vault list](pb_env_vault_list.md) | List the workspace's vaults |
| [pb environments](pb_environments.md) | List enrolled machines available to this account |
| [pb exec](pb_exec.md) | Run one command on a machine |
| [pb exit](pb_exit.md) | Send browser traffic through one of your machines |
| [pb exit off](pb_exit_off.md) | Stop sending browser traffic through an exit node |
| [pb exit offer](pb_exit_offer.md) | Offer a machine as an exit node |
| [pb exit status](pb_exit_status.md) | Show whether traffic goes through an exit node |
| [pb exit stop](pb_exit_stop.md) | Stop offering a machine as an exit node |
| [pb exit use](pb_exit_use.md) | Send browser traffic through a machine |
| [pb inbox](pb_inbox.md) | See files sent to you and answer requests |
| [pb inbox approve](pb_inbox_approve.md) | Approve an exact team file request |
| [pb inbox decline](pb_inbox_decline.md) | Decline an exact team file request |
| [pb inbox path](pb_inbox_path.md) | Show this machine's Inbox directory |
| [pb inbox policy](pb_inbox_policy.md) | Show or update team file acceptance |
| [pb inbox requests](pb_inbox_requests.md) | List team file requests |
| [pb inbox reset](pb_inbox_reset.md) | Restore the default Inbox directory |
| [pb inbox set](pb_inbox_set.md) | Set this machine's Inbox directory |
| [pb install](pb_install.md) | Install this executable and its local service |
| [pb login](pb_login.md) | Add this computer to your account, or sign in again, through browser approval |
| [pb logout](pb_logout.md) | Sign out on this computer |
| [pb ls](pb_ls.md) | List your machines (short for pb machine list) |
| [pb machine](pb_machine.md) | List, add, rename and remove machines |
| [pb machine add](pb_machine_add.md) | Print Linux/macOS and Windows machine enrollment commands |
| [pb machine availability](pb_machine_availability.md) | Set machine sleep availability |
| [pb machine list](pb_machine_list.md) | List enrolled machines |
| [pb machine rename](pb_machine_rename.md) | Rename a machine |
| [pb machine revoke](pb_machine_revoke.md) | Disconnect and revoke a machine |
| [pb machine tag](pb_machine_tag.md) | Show or change a machine's tags |
| [pb mcp](pb_mcp.md) | Let AI agents use Paperboat on this computer |
| [pb mcp install](pb_mcp_install.md) | Connect AI agents to Paperboat |
| [pb mcp uninstall](pb_mcp_uninstall.md) | Take Paperboat out of AI agents |
| [pb new](pb_new.md) | Open a fresh terminal on this machine in the current directory |
| [pb pair](pb_pair.md) | Pair this machine from a recipe token or a one-shot enrollment token |
| [pb ping](pb_ping.md) | Measure authenticated connectivity to a machine |
| [pb policy](pb_policy.md) | Read, test and change the workspace access policy |
| [pb policy explain](pb_policy_explain.md) | Explain who can do what under the policy |
| [pb policy get](pb_policy_get.md) | Print the saved workspace policy |
| [pb policy restore](pb_policy_restore.md) | Restore an earlier policy version |
| [pb policy schema](pb_policy_schema.md) | Print the policy file JSON Schema |
| [pb policy set](pb_policy_set.md) | Validate and save a workspace policy file |
| [pb policy test](pb_policy_test.md) | Validate a policy file and run its tests |
| [pb policy versions](pb_policy_versions.md) | List saved policy versions |
| [pb port](pb_port.md) | Set a machine's front desk |
| [pb port front-desk](pb_port_front-desk.md) | Show or set where unnamed addresses of a machine go |
| [pb preview](pb_preview.md) | Share a local app with a tunnel that ends by itself |
| [pb preview access](pb_preview_access.md) | Show or change who can open this preview |
| [pb preview delete](pb_preview_delete.md) | Delete a temporary tunnel |
| [pb preview inspect](pb_preview_inspect.md) | Show daemon-local HTTP captures |
| [pb preview ip-rules](pb_preview_ip-rules.md) | Show or set which client addresses may open this preview |
| [pb preview key](pb_preview_key.md) | Manage access keys, for scripts and webhooks that can't sign in |
| [pb preview key create](pb_preview_key_create.md) | Create an access key and show it once |
| [pb preview key delete](pb_preview_key_delete.md) | Delete an access key, by name or ID |
| [pb preview key list](pb_preview_key_list.md) | List access keys |
| [pb preview list](pb_preview_list.md) | List tunnels that end by themselves |
| [pb preview make-permanent](pb_preview_make-permanent.md) | Keep a temporary tunnel: same link, no time limit |
| [pb preview replay](pb_preview_replay.md) | Send one captured HTTP request again, as it was or edited |
| [pb preview status](pb_preview_status.md) | Show a temporary tunnel's status |
| [pb preview stop](pb_preview_stop.md) | Stop a temporary tunnel |
| [pb recipe](pb_recipe.md) | Create and manage recipes that pair and set up machines |
| [pb recipe create](pb_recipe_create.md) | Create a recipe from a file and print its token once |
| [pb recipe list](pb_recipe_list.md) | List the workspace's recipes |
| [pb recipe revoke](pb_recipe_revoke.md) | Revoke a recipe and remove its machines |
| [pb recipe rotate](pb_recipe_rotate.md) | Give a recipe a new token; its machines keep working |
| [pb recipe schema](pb_recipe_schema.md) | Print the recipe file JSON Schema |
| [pb recipe show](pb_recipe_show.md) | Show a recipe, its file and its machines |
| [pb recipe update](pb_recipe_update.md) | Change a recipe from its file |
| [pb recordings](pb_recordings.md) | List and replay terminal recordings |
| [pb recordings export](pb_recordings_export.md) | Write a recording as an asciicast v2 file |
| [pb recordings key](pb_recordings_key.md) | Manage a team's recording key |
| [pb recordings key replace](pb_recordings_key_replace.md) | Replace the team's recording key with a new one signed by your copy of the current key |
| [pb recordings key reset](pb_recordings_key_reset.md) | Replace a recording key nobody holds any more; older recordings become unreadable |
| [pb recordings key status](pb_recordings_key_status.md) | Show the team's recording key generation, whether you hold a copy and who is waiting for one |
| [pb recordings list](pb_recordings_list.md) | List the recordings you may see |
| [pb recordings play](pb_recordings_play.md) | Replay a recording in this terminal |
| [pb recordings share](pb_recordings_share.md) | Share a recording by link, or show and change its link |
| [pb recordings share stop](pb_recordings_share_stop.md) | Stop sharing a recording |
| [pb recordings start](pb_recordings_start.md) | Start recording the terminal session you are attached to |
| [pb recordings stop](pb_recordings_stop.md) | Stop the recording of the terminal session you are attached to |
| [pb relay](pb_relay.md) | List the relays your connections may use |
| [pb relay list](pb_relay_list.md) | List Paperboat relay regions and self-hosted relays |
| [pb reset](pb_reset.md) | Remove the current Paperboat setup before fresh enrollment |
| [pb resolve](pb_resolve.md) | Resolve a peer machine's loopback address and forwarded ports |
| [pb rsync](pb_rsync.md) | Run rsync with Paperboat machine resolution |
| [pb scp](pb_scp.md) | Run scp with Paperboat machine resolution |
| [pb send](pb_send.md) | Send files or folders to a machine's Paperboat Inbox |
| [pb send cancel](pb_send_cancel.md) | Cancel a file transfer batch |
| [pb send destination](pb_send_destination.md) | Show the default transfer destination |
| [pb send destination clear](pb_send_destination_clear.md) | Clear the default transfer destination |
| [pb send destination set](pb_send_destination_set.md) | Set the default transfer destination |
| [pb send list](pb_send_list.md) | List file transfers |
| [pb send status](pb_send_status.md) | Inspect a file transfer |
| [pb service](pb_service.md) | Publish Services: names for ports and LAN hosts of a machine |
| [pb service hosts](pb_service_hosts.md) | Show the hosts of a published subnet and their addresses |
| [pb service ls](pb_service_ls.md) | List published services |
| [pb service ports](pb_service_ports.md) | Add or remove the ports of a published LAN service |
| [pb service ports add](pb_service_ports_add.md) | Make a published service open these ports |
| [pb service ports remove](pb_service_ports_remove.md) | Stop a published service opening these ports |
| [pb service publish](pb_service_publish.md) | Publish a port, a host or a subnet through a machine |
| [pb service rename](pb_service_rename.md) | Rename a published service |
| [pb service unpublish](pb_service_unpublish.md) | Remove a published service |
| [pb session](pb_session.md) | List, reopen, share and close terminal sessions |
| [pb session attach](pb_session_attach.md) | Choose and attach to a durable terminal session |
| [pb session close](pb_session_close.md) | Close one or all terminal sessions |
| [pb session delete](pb_session_delete.md) | Delete a closed terminal session record |
| [pb session join](pb_session_join.md) | Join an explicitly shared terminal with recent output |
| [pb session list](pb_session_list.md) | List terminal sessions on every machine, or on one |
| [pb session participants](pb_session_participants.md) | Show terminal sharing and connected participants |
| [pb session remove](pb_session_remove.md) | Remove a teammate, including access through an all-team grant |
| [pb session rename](pb_session_rename.md) | Rename a terminal session |
| [pb session share](pb_session_share.md) | Grant a team or teammate viewer or interactive access |
| [pb session shared](pb_session_shared.md) | List owned and explicitly shared terminal sessions |
| [pb session unshare](pb_session_unshare.md) | End sharing while preserving the owner's terminal |
| [pb set](pb_set.md) | Change which account uses Paperboat on this computer (administrator) |
| [pb setup](pb_setup.md) | Set up this machine for Paperboat |
| [pb sftp](pb_sftp.md) | Run sftp with Paperboat machine resolution |
| [pb ssh](pb_ssh.md) | Connect to a machine with OpenSSH |
| [pb ssh doctor](pb_ssh_doctor.md) | Check SSH integration for a machine |
| [pb ssh trust-host](pb_ssh_trust-host.md) | Approve a changed SSH host identity |
| [pb status](pb_status.md) | Show whether this computer or a machine is online |
| [pb switch](pb_switch.md) | Switch the active Personal or team workspace |
| [pb team](pb_team.md) | Manage teams, members and permissions |
| [pb team accept](pb_team_accept.md) | Accept an invitation bound to this account |
| [pb team activity](pb_team_activity.md) | Search the team audit log (owners, admins, auditors) |
| [pb team activity export](pb_team_activity_export.md) | Export the team audit log as CSV or JSON |
| [pb team attach](pb_team_attach.md) | Attach or detach an explicitly selected personal resource |
| [pb team bucket](pb_team_bucket.md) | The team's own S3-compatible bucket (owners and admins) |
| [pb team bucket get](pb_team_bucket_get.md) | Show the team's bucket and its uses |
| [pb team bucket remove](pb_team_bucket_remove.md) | Disconnect the team's bucket |
| [pb team bucket set](pb_team_bucket_set.md) | Connect or change the team's bucket |
| [pb team cancel-invite](pb_team_cancel-invite.md) | Cancel an outstanding invitation |
| [pb team create](pb_team_create.md) | Create a team by paying for its seats |
| [pb team decline](pb_team_decline.md) | Decline an invitation bound to this account |
| [pb team delete](pb_team_delete.md) | Delete a team |
| [pb team get](pb_team_get.md) | Show one team: members, machines and permissions |
| [pb team grant](pb_team_grant.md) | Set or revoke an explicit resource permission |
| [pb team invitation](pb_team_invitation.md) | Show an invitation you may receive or administer |
| [pb team invitations](pb_team_invitations.md) | Discover pending invitations received by you or administered for a team |
| [pb team invite](pb_team_invite.md) | Invite a member by email, including before signup |
| [pb team leave](pb_team_leave.md) | Leave a team |
| [pb team list](pb_team_list.md) | List teams |
| [pb team machine](pb_team_machine.md) | Share machines and manage exact team access |
| [pb team machine approval](pb_team_machine_approval.md) | Set whether machines members add wait for an owner or admin |
| [pb team machine approve](pb_team_machine_approve.md) | Accept a machine a member asked to add to the team |
| [pb team machine decline](pb_team_machine_decline.md) | Decline a machine a member asked to add to the team |
| [pb team machine grant](pb_team_machine_grant.md) | Set all-member or selected-member machine capabilities |
| [pb team machine remove](pb_team_machine_remove.md) | Revoke a team-owned machine without personal takeover |
| [pb team machine requests](pb_team_machine_requests.md) | List machines waiting for a team owner or admin |
| [pb team machine share](pb_team_machine_share.md) | Share your personal machine with a team; grants are separate. A team that approves new machines holds it until an owner or admin accepts it |
| [pb team machine transfer-to-personal](pb_team_machine_transfer-to-personal.md) | Return a team-owned machine to the personal account that enrolled it |
| [pb team machine transfer-to-team](pb_team_machine_transfer-to-team.md) | Explicitly transfer your enrollment to team ownership |
| [pb team machine unshare](pb_team_machine_unshare.md) | Withdraw the team's grants while retaining personal ownership |
| [pb team remove](pb_team_remove.md) | Remove a team member |
| [pb team role](pb_team_role.md) | Change a team member's role |
| [pb team scim](pb_team_scim.md) | Directory sync (SCIM) for a team (owners and admins) |
| [pb team scim map](pb_team_scim_map.md) | Map a directory group to a team role |
| [pb team scim setup](pb_team_scim_setup.md) | Open the WorkOS Admin Portal to connect your directory |
| [pb team scim status](pb_team_scim_status.md) | Show directory sync state, last sync and group roles |
| [pb team sso](pb_team_sso.md) | Single sign-on for a team (owners and admins) |
| [pb team sso enforce](pb_team_sso_enforce.md) | Turn Require SSO on or off (shows who loses access first) |
| [pb team sso exempt](pb_team_sso_exempt.md) | Mark or unmark a member as SSO exempt (break-glass) |
| [pb team sso setup](pb_team_sso_setup.md) | Open the WorkOS Admin Portal to verify a domain and connect your identity provider |
| [pb team sso status](pb_team_sso_status.md) | Show SSO connection, verified domains, Require SSO and exemptions |
| [pb team transfer](pb_team_transfer.md) | Transfer team ownership |
| [pb trust](pb_trust.md) | Set up browser HTTPS for local services (shows the certificate prompt again) |
| [pb tunnel](pb_tunnel.md) | Share a port on an address that stays the same |
| [pb tunnel access](pb_tunnel_access.md) | Show or change who can open this tunnel |
| [pb tunnel address](pb_tunnel_address.md) | Change a tunnel's public address |
| [pb tunnel create](pb_tunnel_create.md) | Create a tunnel |
| [pb tunnel delete](pb_tunnel_delete.md) | Delete endpoints and routes while preserving user DNS records |
| [pb tunnel doctor](pb_tunnel_doctor.md) | Diagnose tunnel health |
| [pb tunnel domain](pb_tunnel_domain.md) | Serve a tunnel at hostnames under your workspace's domains |
| [pb tunnel domain add](pb_tunnel_domain_add.md) | Serve a tunnel route at a hostname under a verified workspace domain (pb domain add) |
| [pb tunnel domain list](pb_tunnel_domain_list.md) | List tunnel domains |
| [pb tunnel domain remove](pb_tunnel_domain_remove.md) | Stop serving a tunnel at a hostname |
| [pb tunnel extend](pb_tunnel_extend.md) | Move a tunnel's time limit to now plus --ttl |
| [pb tunnel inspect](pb_tunnel_inspect.md) | Show daemon-local HTTP captures |
| [pb tunnel ip-rules](pb_tunnel_ip-rules.md) | Show or set which client addresses may open this tunnel |
| [pb tunnel key](pb_tunnel_key.md) | Manage access keys, for scripts and webhooks that can't sign in |
| [pb tunnel key create](pb_tunnel_key_create.md) | Create an access key and show it once |
| [pb tunnel key delete](pb_tunnel_key_delete.md) | Delete an access key, by name or ID |
| [pb tunnel key list](pb_tunnel_key_list.md) | List access keys |
| [pb tunnel list](pb_tunnel_list.md) | List tunnels |
| [pb tunnel logs](pb_tunnel_logs.md) | Show tunnel logs |
| [pb tunnel pause](pb_tunnel_pause.md) | Pause new traffic while preserving tunnel identity and configuration |
| [pb tunnel policy](pb_tunnel_policy.md) | Manage permission to activate a private port on demand |
| [pb tunnel policy allow](pb_tunnel_policy_allow.md) | Allow on-demand access to an exact machine port |
| [pb tunnel policy get](pb_tunnel_policy_get.md) | Show an on-demand port policy |
| [pb tunnel policy list](pb_tunnel_policy_list.md) | List on-demand port policies (their IDs and generations) |
| [pb tunnel policy revoke](pb_tunnel_policy_revoke.md) | Revoke an on-demand port policy |
| [pb tunnel rename](pb_tunnel_rename.md) | Rename a tunnel |
| [pb tunnel replay](pb_tunnel_replay.md) | Send one captured HTTP request again, as it was or edited |
| [pb tunnel resume](pb_tunnel_resume.md) | Resume new traffic for a preserved tunnel |
| [pb tunnel route](pb_tunnel_route.md) | Manage tunnel routes |
| [pb tunnel route add](pb_tunnel_route_add.md) | Add a tunnel route |
| [pb tunnel route list](pb_tunnel_route_list.md) | List tunnel routes |
| [pb tunnel route remove](pb_tunnel_route_remove.md) | Remove a tunnel route |
| [pb tunnel route update](pb_tunnel_route_update.md) | Update a tunnel route |
| [pb tunnel show](pb_tunnel_show.md) | Show a tunnel |
| [pb tunnel status](pb_tunnel_status.md) | Show tunnel health |
| [pb uninstall](pb_uninstall.md) | Completely remove Paperboat from this machine |
| [pb update](pb_update.md) | Update pb from the signed Paperboat release |
| [pb update bundle](pb_update_bundle.md) | Save an official update and its signed proof for offline installation |
| [pb update check](pb_update_check.md) | Check the signed Paperboat release without installing it |
| [pb update settings](pb_update_settings.md) | View or change automatic update settings |
| [pb update status](pb_update_status.md) | Show installed Paperboat update state |
| [pb version](pb_version.md) | Print the pb version |
| [pb wait](pb_wait.md) | Wait for a machine readiness condition |
| [pb wake](pb_wake.md) | Wake a published LAN host with Wake-on-LAN |
