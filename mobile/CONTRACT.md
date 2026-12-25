# Paperboat Android app: layer contract

Every layer change updates this file with its producers and consumers in the same commit.

| Layer | Path |
|---|---|
| Go core (gomobile) | `cli/mobile/` (package `mobile`, Java package `cloud.paperboat.core`) |
| Android native: core plugin, VPN service, Keystore, share-in, manifest | `mobile/android/app/src/main/kotlin/cloud/paperboat/app/{MainActivity.kt,core/,vpn/}`, `AndroidManifest.xml` |
| Android native: terminal view (libghostty-vt + JNI + Canvas) | `mobile/android/app/src/main/kotlin/cloud/paperboat/app/terminal/`, `mobile/android/app/src/main/cpp/`, `mobile/native/libghostty-vt/` |
| Build and CI | `mobile/android/**/*.gradle.kts`, `mobile/tool/`, `.github/workflows/mobile.yml` |
| Flutter UI | `mobile/lib/`, `mobile/test/`, `mobile/pubspec.yaml`, `mobile/assets/` |

applicationId / namespace: `cloud.paperboat.app`. App name: `Paperboat`. minSdk 26 (VpnService + Keystore AES/GCM
behave uniformly from 26; gomobile `-androidapi 26`, as tailscale-android does), targetSdk/compileSdk 36.
Toolchain pins (in `.github/workflows/mobile.yml` and `mobile/android/`): Flutter 3.50.3, AGP 9.3.1, Gradle 9.5.0, Kotlin
2.4.20, JDK 17, NDK 28.2.13676358, zig 0.17.0, gomobile v0.0.0-20261210021432-8278c22f72ca.
Server URL: build-time `--dart-define=PAPERBOAT_SERVER_URL=...` from the workflow's `vars.PAPERBOAT_DEFAULT_SERVER_URL`;
no domain literal anywhere in code (tools/check_domains.py). Dart passes it to native in `core.init`.

## 1. Dart ↔ Kotlin

MethodChannel `paperboat/core`. Every call: `invokeMethod(name, Map args)` → `Map` result (or `null`).
Errors: `PlatformException(code, message, details)` where `code` is a stable string (below) and `message` is a
user-facing sentence that names the step that failed and what to do (console wording rules: say "machine",
≤20 words, no raw server codes). Unless the user caused it, `message` ends "Support reference: support_…."
(the server's reference for a refusal, else the one the core reported it with). Dart shows `message` as is.
`details` is that same support reference as a plain string (the core's JSON error `{"code","message","reference"}`;
absent when the user caused it): Dart tags its own events with it (`support_reference`)
and never reads the sentence for it.
Transfer and terminal event messages follow the same rule.

EventChannel `paperboat/events`: stream of `Map` with key `type`.

### Methods

| Name | Args | Result |
|---|---|---|
| `core.init` | `{serverUrl, reportingDsn, release}` (both from `--dart-define=PAPERBOAT_MOBILE_DSN`/`PAPERBOAT_RELEASE`; empty = no reporting) | `{signedIn: bool, account?: Account, vpn: VpnState, serverUrl, customServer: bool, localDomain: String ("" until known), workspace?: {id, name, kind} (signed in only), updateRequired: bool (the server refused this app version), errorReports: bool (the core's last choice), reportsAllowed: bool (at least one account is signed in on this device and every one is on the build's own server; the app and the core send no error reports otherwise)}` |
| `server.set` | `{url}` (signed out only; an https origin, checked to answer `/v1/client-configuration`; `""` = the build's server) | same as `core.init`; Kotlin reopens the core on the chosen server. Sign-out returns to the build's server |
| `signIn.start` | `{deviceName?: String}` (the name the person gave this device, at most 120 bytes without line breaks; absent or blank keeps the model name the app started with; it is sent as the sign-in's `client_label`, which every machine list shows) | `{userCode, verificationUri, verificationUriComplete, expiresIn: int}` — Dart opens `verificationUriComplete` with `browser.open` |
| `signIn.wait` | `{}` | `{account: Account}` when approved (while it waits Kotlin holds the process in the foreground with a "Signing in to Paperboat" notification, as Tailscale's login: type systemExempted with VPN consent, shortService before it; then Android 13+ is asked to allow notifications, so the account and VPN notices below can show). Errors: `access_denied`, `expired`, `cancelled`, `network` |
| `signIn.cancel` | `{}` | `null` |
| `signOut` | `{}` | `{accounts: int, message?: String}` (`accounts`: the accounts still signed in on this device; `message` when the server could not be told: the device is signed out anyway. The core moves to the account used last, or stays signed out in an empty slot; Kotlin then reopens the core, and wipes the Keystore only when `accounts` is 0. The server chosen with `server.set` is kept. First the account's machine names, addresses, routes and local domain stop answering; then it stops the VPN, closes terminals, cancels transfers, revokes this device's session on the server and wipes keys. A reply still in flight from `machines.list`, `terminals.list`, `tunnels.list`, `terminal.sessions`, `workspaces.list`, `machines.inbox`, `teamInbox.requests` or `teamInbox.transfers` fails with `signed_out`; `files.send` and `machines.inboxDownload` are refused with `signed_out` once signed out, keeping nothing) |
| `accounts.list` | `{}` | `{items: [SavedAccount]}`: every account signed in on this device, most recently used first |
| `account.switch` | `{id}` (a `SavedAccount.id`; `""` = an empty slot to sign in one more account) | `null` from the core; Kotlin, as for `server.set`: stops the VPN service, calls the core, reopens it (in the chosen slot) and answers `core.state` of the reopened core. The other accounts stay signed in. Errors: `invalid_request`, `not_found` (no longer signed in), `busy` (signing out) |
| `reporting.set` | `{on: bool}` | `{on}`: error reports of the core on or off (the app's Settings switch, sent at every start and on change); kept in the app's storage so a start without the UI (the VPN) obeys it. Off: nothing is sent, and only a support reference the server gave is shown. Error `internal` when it could not be saved (it still applies until the app restarts) |
| `app.foreground` | `{foreground: bool}` | `null`: tells the core whether the app is on screen. The core holds one long poll for the signed-in account (`POST /v1/account/events/wait`) and emits `data.changed` when something moved; `false` stops it, `true` asks at once for what moved meanwhile. A new core assumes foreground. Go core (`cli/mobile/account_events.go`), default branch |
| `machines.list` | `{}` | `{machines: [Machine], localDomain: String?, refusedDomain: String?, workspace: String (id)}`: `refusedDomain` is a domain the chosen server uses that this phone does not take from it; computers and phones in the server's order (online first, then by name), the phone in hand too; `workspace` is the workspace the rows are from; drop a reply whose `workspace` is not the current one. Error `conflict` when the workspace changed while loading, `signed_out` when the device signed out meanwhile (the same for the lists named under `signOut`) |
| `exit.list` | `{}` | `{machines: [{id, alias, online}], selected?: {id, alias, state: "active"\|"offline"\|"not_allowed"}}` |
| `exit.set` | `{machineId: String}` (`""`: none) | `VpnState`; the running VPN takes the new routes (event `exit`, for Kotlin only) |
| `vpn.routes` | `{}` | `{routes: [CIDR]}` for the TUN: the machines' range, and with an exit node every public address (Kotlin only) |
| `service.wake` | `{serviceId}` | `null`: the publishing machine sends Wake-on-LAN; the server refuses who may not, and a host without a known MAC (codes `machine_offline`, `no_mac`) |
| `service.wakeStatus` | `{machineId}` | `{items: [{id, mac, state?, error?}]}`: each published host's MAC ("" until learned) and its last wake, `waiting`, `on`, `no_answer` or `not_sent` |
| `machine.setDeviceType` | `{machineId, deviceType: String}` | `null`: `PATCH /v1/machines/{id}` with `{device_type}`; `deviceType` is one of the 12 ids in `shared/devicetype` (laptop, desktop, server, cloud, mac-mini, mac-studio, raspberry-pi, phone, linux, macos, windows, android) or `""` for Automatic (the machine's detected type). An id outside the list is `invalid_request` and never sent; the server's refusal (`forbidden`, `refused`) carries its own sentence naming the step. Then reload `machines.list`. Go core (`cli/mobile/machines.go`), passes through Kotlin's default branch |
| `machine.rename` | `{machineId, name: String, phone?: bool}` | `{name}`: `PATCH /v1/machines/{id}` with `{alias}`, the name made a valid one first (`shared/machinename.Sanitize`; a phone's, with `phone: true`, stays as typed) and answered as saved. A blank name or one the server does not allow (reserved) is `invalid_request`, a name another machine has is `refused`, and a person who may not manage the machine gets `forbidden`. Then reload `machines.list`. Go core (`cli/mobile/machines.go`), passes through Kotlin's default branch |
| `workspaces.list` | `{}` | `{items: [Workspace], current: String (id)}`: every workspace of the account, Personal first, read unscoped. A selected workspace no longer listed falls back to Personal (a `workspace` event with `message`) |
| `workspace.set` | `{id}` | `{current: {id, name, kind, role}}`: from now on every list, terminal, transfer, Files call and the VPN's names, addresses and routes are that workspace's (`?workspace=<id>` on each workspace request, as the console and `pb switch`). Open terminals close (`closed`, message "Switched to <name>; reopen this terminal there."), sends and downloads are cancelled (message "Switched to <name>; start this transfer again there."), live VPN flows are reset while the VPN stays on; received files keep arriving. Kept per account across restarts; default Personal. Errors: `invalid_request`, `not_found` (unknown or left), `forbidden` (SSO needed: sign in with SSO on the web console first); when the new workspace's machines cannot be read the switch stands with an empty list and the error names that step. Then reload every list. A `terminal.open` that crosses a switch fails with `conflict` (open it again); a `files.send` or `machines.inboxDownload` started during one is either cancelled by it (with the message above) or runs wholly in the new workspace |
| `terminal.sessions` | `{machineId}` | `{sessions: [TerminalSession]}` |
| `terminals.list` | `{machineId?, closed?: bool, q?, limit?: int (1-200, default 50), offset?: int}` | `{sessions: [TerminalRow], total: int, nextOffset: int?}`: the console's Terminals list (open ones, or closed with `closed: true`), all machines or one; `nextOffset` is null on the last page. `terminals.list` and `tunnels.list` also return `workspace` (id), as `machines.list` |
| `terminals.details` | `{ids: [String]}` (1-200 ids of listed terminals) | `{sessions: {<id>: {title, folder, running, attached?: int}}}`: what the terminals' machines say, read from each over the app's encrypted stream (one per machine, 8 machines at once, 3 s in all); the server only signs the question. A terminal whose machine did not answer is absent; `attached` is absent when this account may not know who is attached. The list shows its rows first |
| `tunnels.list` | `{machineId?, ended?: bool, q?, cursor?, limit?}` | `{items: [{id, name, url, target, state, status, machineId, access, endsAt?}], total: int, nextCursor: String ("" on the last page)}`: every tunnel, or with `ended` those that ended; `name` is "" for one without a name; `url` is https, `host:port` for a tunnel of public TCP or UDP ports only, or "" (nothing to open); `state` active/paused/ended/deleted, `status` the server's summary code (a temporary tunnel: `ready`, `starting`, `origin_unavailable`, `owner_disconnected` or `expired`); `access` me/people/anyone/anyoneAddress/team; `endsAt` only when it ends by itself |
| `console.url` | `{}` | `{url}`: the web console's https address from the server's discovery answer (menu entries the app does not show itself open there with `browser.open`); error `not_found` when the server has none |
| `server.features` | `{}` | `{features: [String]}`: what the account's server has beyond what every server has (`shared/serverfeature`). The app shows an entry for such a thing only when its name is there |
| `usage.get` | `{}` | `{workspace, at: String, included?: IncludedTraffic, includedError?: String, traffic?: Traffic, trafficError?: String}`: the selected workspace's numbers as the console works them out (`GET /v1/billing/workspaces/…` and `GET /v1/usage` over the included traffic's window, the calendar month without one, the last 30 days when billing cannot be read). A part this account may not see (403), or the server does not have, is absent with no error; a part that could not be read is absent with its sentence, and the app keeps what it had. The call fails as a whole when neither could be read, or with `signed_out` / `update_required`. Go core (`cli/mobile/usage.go`), default branch |
| `terminal.open` | `{machineId, sessionId?: String, name?: String}` | `{handle, sessionId, sessionName, named: bool (a person chose the name), platform}` (`platform`: the machine's, as in `Machine`; on `windows` the terminal resizes in ConPTY's way) — starts streaming into the native terminal model for `handle`; state via events |
| `terminal.reconnect` | `{handle}` | `null` |
| `terminal.close` | `{handle}` | `null` (detach; the session keeps running on the machine) |
| `terminal.end` | `{handle}` | `null` (ends the session on the machine) |
| `terminal.theme` | `{}` | `{id}`: the account's default terminal theme, a theme's id or `automatic`. A phone's own choice stays in the app and wins over it |
| `terminal.setTheme` | `{id}` | `{id}`: changes the account's default, for every browser and phone without a choice of its own |
| `terminal.input` | `{handle, data: Uint8List}` | `null` (extra-keys row; the native view sends typed keys itself) |
| `files.pick` | `{source?: "files"\|"folder"\|"photos"\|"camera"}` | `{files: [LocalFile]}` (system picker, one folder of it, the photo picker, or one picture from the camera app written to the app's cache; no permission; empty list if cancelled) |
| `files.thumbnail` | `{uri}` | a small JPEG (bytes) of a picked picture, or `null` |
| `files.send` | `{machineId, files: [LocalFile]}` | `{transferId}`; progress via events. Four sends to machines and one to a phone run at once, the rest wait (`waiting`); at most 100 are kept, failed ones that wait for Retry included |
| `phones.list` | `{}` | `{phones: [{id, name, online: bool, lastSeenAt?: String}]}`: the account's other phones signed in with the app (the phones of `GET /v1/machines` in the personal workspace, without this one). `online`: Paperboat is open on it. Go core (`cli/mobile/files_phones.go`), default branch |
| `files.sendLater` | `{machineIds: [String], files: [LocalFile]}` | `{transferIds: [String]}`, one transfer for each computer, which takes files later (`canReceiveLater`). One of the account's own online machines gets the files once and sends them on, one computer after another, as `pb send` there does: into storage, or to a machine that keeps them up to 7 days; its copies go with the last send. `done` once they are kept, with a `message` that says where. Fails with the console's words when nothing can keep them |
| `files.keepers` | `{machineIds: [String], carrierId?: String}` | `{keepers: [{id, stored?, holder?, holderId?, notAllowed?}]}`: what would keep files for these offline computers: storage, or the machine named `holder` (its id `holderId`, for `machines.inboxSend`); neither when nothing can (`notAllowed`: the team's policy `hold_files` does not let one). Asked for files that one of the account's online machines would send, or with `carrierId` for files that machine already has in its Inbox |
| `files.sendToPhone` | `{appId, files: [LocalFile]}` | `{transferId}`; progress as `files.send`'s, with `appId` in place of a machine. A folder goes as to a computer and arrives as a folder. The files wait on one of the account's own online machines (never a team's) until that phone collects them; `done` once the machine has them all, with a `message` naming that machine when the phone is closed. The server refuses another account's phone, a signed-out one and this device itself |
| `files.cancel` | `{transferId}` | `null` |
| `files.retry` | `{transferId}` | `null`. Error `not_found` when the transfer is gone (cancelled, or dropped by a workspace switch or sign-out, even after the app last saw it) |
| `inbox.list` | `{}` | `{files: [InboxFile], receiving: bool, error?: String, unsaved?: {count: int, message: String, fix: "folder"\|"storage"\|"retry"}}`; `error` is why the last collection of files sent to this device failed (the path that failed and a support reference), gone once a collection connects again or the account signs out. Every received file is saved by itself to the folder chosen with `files.chooseSaveFolder`, else `Downloads/Paperboat` (a taken name gets a number), and leaves the app's own Inbox once it is there; the list holds the saved files (`folder` set; one deleted elsewhere on the phone drops out) and those still only in the app. `unsaved` counts the latter, says why, and names the fix: choose a folder, allow storage (`inbox.saveAgain`; Android 8-9), or try again. A folder sent to this phone is one item (`isFolder`, `items`). Hidden files are listed like any other; only Paperboat's own names at the top of the Inbox are left out (`cli/internal/inbox/owned_names.go`), and a received item of such a name is stored as the next numbered one. An `id` is a name, or for something inside a received folder its slash path |
| `inbox.open` | `{id}` | `null` (system viewer, on the saved file, or the one still in the app) |
| `inbox.share` | `{ids: [String]}` | `null` (system share sheet); a folder named shares every file in it |
| `inbox.folder` | `{id}` | `{files: [InboxFile]}`: one level of a received folder, folders first, at most 1,000; error `not_found` when it is gone. Go core for a folder still in the app, **Kotlin** for a saved one |
| `inbox.localFiles` | `{ids: [String]}` | `{files: [LocalFile]}`: received items as the send calls take them, a folder with `folder: true`. **Kotlin** |
| `link.share` | `{text}` | `null`: offers `text` (a share link, at most 4096 characters) to another app in Android's share sheet. **Kotlin** |
| `inbox.delete` | `{id}` | `null`: deletes the file, or the folder with everything in it, at any depth, from the folder it was saved to; error `file` when that folder cannot be reached |
| `machines.inbox` | `{machineId, q?}` (`q`: case-insensitive name filter, ≤160 bytes, no NUL) | `{items: [MachineInboxFile], total: int, truncated: bool}`: the machine's newest 200 files, filtered by `q` in the core; `total` is the machine's file count, `truncated` = `total` > the files listed (a search may miss older files). List, download and delete go to the machine itself over the app's native stream (direct or relay, never an edge); the server only signs the stream and one single-use credential per operation (`POST /v1/machines/{id}/inbox/native`). A team owner or admin who manages a member's machine but has no file access to it gets `not_found` (fails closed). Errors: `machine_offline` (the server says it is offline), `machine_unavailable` (the machine turned off receiving files or could not open its Inbox: retry later; never shown as offline), `network` (no direct or relay path; the message names it), `machine_update_required`, `not_found` |
| `machines.inboxDownload` | `{machineId, fileId, name, folder?: true}` | `{transferId}`: downloads into this device's Inbox (`inbox.list`) under a cleaned name (last path element, portable characters, ≤255 bytes; a hidden file keeps its dot; `.`, `..` and an empty name become `file`; a taken name, or one Paperboat uses for its own files, gets " (2)"). `fileId` is the id of any item, at any depth. `folder: true`: it is a folder, downloaded whole as a zip the machine makes, saved as `<name>.zip`; progress as `transfer` events with `incoming: true`; `files.cancel` and `files.retry` take the id. A failed download keeps the bytes it wrote in a hidden file in the Inbox and a retry asks the machine for the rest (`Range` with `If-Range` on the file's `ETag`, as the laptop Inbox resumes); a file that changed on the machine meanwhile, or a machine that sends no `ETag`, is downloaded whole again; Cancel, a workspace switch or sign-out delete the kept bytes. Two run at once, the rest wait. Failures arrive as a `failed` event (offline, over 2 GiB, no room on the device, stalled 30 s). The `done` event carries `inboxId`: the name the file was saved under, for `inbox.open` (a tap on a machine's file opens it once saved) |
| `machines.inboxDelete` | `{machineId, fileIds: [String] (1-200)}` | `{deleted: [id], failed: [{id, code, message}]}`; an error only when nothing was deleted. Credentials are signed per 20 files, just before use, each chunk on its own native stream; a file whose credential the machine did not accept fails alone with `expired` (try again). After a machine-wide failure (offline, unreachable, signed out) the remaining files fail with it, without more calls |
| `machines.inboxFolder` | `{machineId, fileId}` | as `machines.inbox`, with `leftOut?: true`: one level of the folder `fileId` (any folder's id, at any depth), folders first, at most 1,000. Every item has its own id, which every `machines.inbox…` call takes. Hidden files are listed like any other. Links are not listed; `leftOut` says the folder holds some |
| `machines.inboxSend` | `{machineId, fileIds: [String] (1-100), destinationId, sendId?, holderId?: String, phone?: true}` | `{sendId, sends: [{id, state, sent?, size?, error?}]}`: the machine sends its files and folders to another machine itself, and goes on when the app is closed. Without `sendId` it starts them; with it, it says how far those are. `holderId` (from `files.keepers`) is the machine that keeps the files while the destination is offline; pass the same one when asking how far. `phone: true` says `destinationId` is another phone of the account (`phones.list`): files and folders go the same way, the sending machine's `pb send` finds the phone, and the answer and asking again are as for a computer (`sent`: the phone has them, or the machine keeps them until Paperboat is open on it). `state`: `starting`, `sending`, `sent`, `failed` (`error`: pb send's code), `not_signed_in`, or `unknown` (no answer: ask again). Errors: `machine_offline`, `machine_unavailable`, `network` |
| `machines.inboxShare` | `{machineId, fileIds: [String] (1-100), bytes: int, accessMode: "public"\|"private", lifetimeHours: 1\|8\|24}` | `{url, expiresAt, accessMode}`: a share link (a temporary tunnel; one file opens itself, a folder or several items as a page) like the console's Share link; the core waits up to 30 s for the edge to route it. `url` is https. `bytes` is their size as far as the list says it (a folder's is not known): more than the server's `shared_file_max_bytes` is refused before the server is asked. Errors: `machine_offline`, `not_found`, `file_too_large`, `forbidden`, `busy` (not ready yet: try again) |
| `teamInbox.requests` | `{}` | `{requests: [TeamInboxRequest]}`: pending requests addressed to the user ("Waiting for you"), up to 1000 |
| `teamInbox.decide` | `{requestId, decision: "approve"\|"decline", expectedGeneration: int}` | `TeamInboxRequest` (updated). Errors: `conflict` (changed or already answered: refresh), `expired`, `forbidden`, `not_found` |
| `teamInbox.transfers` | `{}` | `{transfers: [{requestId, fileCount, sourceMachineName, destinationMachineName, committedBytes, totalBytes, state: "sending"\|"paused"\|"failed", pauseReason?, holderName?, outgoing: bool}]}`: the console's Transfers list (approved requests the user sends or receives, failed ones until they expire). Files kept until their computer is back are `paused` with `pauseReason` `waiting_uploading`, `waiting_approval`, `waiting_holder_offline`, `waiting_holder_signed_out`, `waiting_destination_offline`, `waiting_destination_starting`, `waiting_delivering` or `waiting_storage`; `holderName` is the machine that keeps them, empty for storage |
| `teamInbox.files` | `{ids: [String]}` (1-200 ids of listed requests or transfers) | `{files: {<id>: [{name, size}]}}`: the file names, which Paperboat's servers hold only sealed: the user's machine the files go to (or come from) opens the list and answers over the app's encrypted stream. A request whose machine did not answer is absent. The lists show their rows first |
| `files.transferMode` | `{}` | `{mode: "automatic"\|"unlimited"}` |
| `files.setTransferMode` | `{mode: "automatic"\|"unlimited"}` | `{mode}`; another mode: `invalid_request` |
| `vpn.start` | `{}` | `VpnState` (Android 13+: Kotlin first asks to allow notifications, once per tap, and goes on whatever the answer; then the system consent dialog if needed; error `vpn_denied`) |
| `vpn.stop` | `{}` | `VpnState` |
| `vpn.state` | `{}` | `VpnState` |
| `ca.info` | `{}` | `{fingerprint: String, installed: bool?}` (`installed` null when unknown) |
| `ca.save` | `{}` | `{fileName}` — writes `Paperboat-local-CA.crt` to Downloads (Android 8-9 first ask for storage) |
| `settings.openSecurity` | `{}` | `null` (opens Android "Encryption & credentials" / security settings) |
| `browser.open` | `{url}` | `null` (ACTION_VIEW). https anywhere; plain http only to a machine: a name under `localDomain` or a 100.127.x.y address. The page `signIn.start` returned opens in a Custom Tab in the app's task, and when `signIn.wait` succeeds the app comes back over it (as Tailscale's login) |
| `share.pending` | `{}` | `{files: [LocalFile]}` files shared into the app from another app, then cleared |
| `app.info` | `{}` | `{version, build, serverUrl, deviceName}` |
| `device.name` | `{}` | `{name}`: this device's name as the server has it (`GET /v1/machines/{own machine id}`; the console may have renamed it). Go core (`cli/mobile/device_name.go`), passes through Kotlin's default branch |
| `device.rename` | `{deviceName}` | `{name}`: `PATCH /v1/machines/{own machine id}` with `{alias}`; a blank or too long name is `invalid_request` and never sent. Same file and branch |
| `about.info` | `{}` | `{commit, privacyUrl, privacyError?}`: the core's source revision and the privacy policy address from the server's discovery (`privacy_url`; `""` when the server publishes none; `privacyError` is why it could not be asked). Go core, passes through Kotlin's default branch |
| `report.send` | `{}` | `{reference}`: makes the redacted diagnostic bundle `pb bugreport` makes (the failures the core recorded, app version, VPN on/off), uploads it with the signed-in account and answers its `support_…` reference; no copy stays on the device. Errors `signed_out`, `network`, `internal`. Go core (`cli/mobile/diagnostics.go`), default branch |
| `permissions.status` | `{}` | `{notifications: bool?, batteryUnrestricted: bool?}`: `NotificationManagerCompat.areNotificationsEnabled()` and `PowerManager.isIgnoringBatteryOptimizations(packageName)`; null when Android cannot tell. **Kotlin** |
| `settings.open` | `{page: "app"\|"notifications"\|"battery"\|"vpn"\|"network"}` | `null`: `ACTION_APPLICATION_DETAILS_SETTINGS` for the package, `ACTION_APP_NOTIFICATION_SETTINGS` (`EXTRA_APP_PACKAGE`), `ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS` (the list), `ACTION_VPN_SETTINGS`, `ACTION_WIRELESS_SETTINGS` (Network & internet, where Private DNS is); each falls back to `ACTION_SETTINGS`. **Kotlin** |
| `inbox.saveAgain` | `{}` | `null`: tries again to save the files that are still only in the app (Android 8-9 first ask for storage); an `inbox` event follows |
| `files.saveFolder` | `{}` | `{name: String?}`: the folder received files are saved to: its name, null for `Downloads/Paperboat` |
| `files.chooseSaveFolder` | `{}` | `{name: String?}`: Android's folder picker (access kept across restarts); cancelling keeps the folder there was. Error `unavailable` (no picker, Android TV) |
| `files.resetSaveFolder` | `{}` | `{name: null}`: back to `Downloads/Paperboat` |
| `screen.protect` | `{key: String, level: "secure"\|"recents"\|"off"}` | `null`: while any key is `secure` the screen is out of screenshots, recordings and recents (FLAG_SECURE: the sign-in code); `recents` hides only the recents thumbnail on Android 13+ (the terminal), FLAG_SECURE before. Keys are independent; `off` drops one. Error `invalid_request` for another level |

While the VPN is on, `PaperboatVpnService` shows an ongoing notification (title "Paperboat VPN is on", text "<workspace> · Connecting|Reconnecting", or the workspace alone when connected, tap opens the app, action "Disconnect"; after the VPN goes off a silent, dismissible "Paperboat VPN is off" with "Connect" on the same id, except after sign-out or a revoked session) and
`PaperboatTileService` is a Quick Settings tile. Both read `VpnStatus`, fed by the `vpn` and `network` events (reconnecting = the device's own network is
down), and both stop the VPN through `PaperboatVpnService.stop` like `vpn.stop`; no new Dart or core surface.

Notification channels (Kotlin only, from the events above): `vpn` (the ongoing VPN notification), `transfers`
(one progress notification from the `transfers` event alone (lane B's core): a dataSync foreground service holds
the process while `active` > 0, so transfers survive the app going to the background; "Sending/Receiving <name>"
when one moves, "Sending/Receiving/Moving <n> files" otherwise, the bar from `sent`/`size`), `files` (each `done` or `failed`
transfer while the app is not on screen: "Sent <name>", "Could not send/receive <name>" + message; "Received <name>" + "Saved to <folder>" once the file
is in the phone's folder, where a tap opens the file, or "Received files are only in Paperboat" + why),
`account` (a `session` event with `signedIn: false` while the VPN is on or the app is in the background, and an
always-on VPN start while signed out), `health` (the VPN could not start). Under always-on lockdown the account and
health notices also say the phone has no internet until the VPN is on and offer Android's VPN settings. A `session`
event with `signedIn: false` also stops a running VPN.

Sign-in, `machines.list` and `terminal.open` answer `server_too_old` when the server lacks an endpoint they need: the message says to update the server and names its address and version. The rest of the app goes on.

### Types (all Maps, snake-free camelCase keys)

- `Account {id, email, displayName}`
- `SavedAccount {id (the account's slot on this device), email, displayName, serverUrl, customServer: bool, current: bool}`
- `Workspace {id ("personal" or the team slug), name, kind: "personal"|"team", role, ssoRequired?: bool, ssoSignedIn?: bool (with ssoRequired)}`
- `Machine {id, alias, online: bool, state: String ("online"|"offline"|"pending"|"disconnected"|"revoked"), platform: String, address: String? ("100.127.x.y"), localAddress: String? ("127.100.x.y"), dnsName: String?, lastSeenAt: String? (RFC3339), canTerminal: bool, canReceiveFiles: bool, canReceiveLater: bool (not now, offline or starting, but files can wait for it), terminalBlocked/filesBlocked: String (""|"offline"|"not_allowed": access rules, changed in the console by an owner/admin|"starting": Paperboat has just started there), shared: bool, teamOwned: bool (a team owns it: the app shows the team’s name as Owner), canManage: bool (the user may change the machine: only then the app offers Change icon), apps?: [{name, port, host: String ("<name>.<machine>.<domain>")}] (published ports that have a name), deviceType: String (the effective icon id, `""` unknown), deviceTypeDetected: String (what the machine reported, `""` unknown), deviceTypeOverride: String? (the person's choice, null = Automatic), services: [{port: int, host: String ("<port>.<machine>.<domain>"), names: [String]}] (published ports, by port), udpPorts: [int] (UDP ports, reached at `address`), lanServices?: [LanService], phone?: {own: bool (the phone in hand), model: String, osVersion: String} (only on a phone, whose row has id, alias, online, state, platform, deviceType, canManage, version and lastSeenAt)}`
- `LanService {id, name, kind: "host"|"subnet", target: String (IP, DNS name or CIDR; shown only), ports: String ("22,80-81"), address: String? ("100.127.128.x", every app with the VPN on), localAddress: String? ("127.100.128.x", the same on a computer running pb), host: String? ("<service>.<machine>.<domain>"), hosts?: [{name, target, ports, address?, localAddress?, host?}] (a subnet's, by address)}`
- `TerminalSession {id, name, named: bool, createdAt: String?}` (`terminal.sessions`: the machine's open sessions, to resume one)
- `TerminalRow {id, name, named: bool, machineId, machine: String (alias), state ("running"\|"unavailable"\|"closing"\|"closed"), createdAt, lastActiveAt?, shared: bool (someone else's, shared with you)}` (`terminals.list`)
- `IncludedTraffic {usedBytes: int, amountBytes?: int (absent: the plan names none, or own edges), ownEdges: bool, throttled?: bool, throttleMbit?: number, resetsAt?: String}`
- `Traffic {period: "billing"|"month"|"30d", totalBytes, directBytes, relayBytes, edgeBytes, otherBytes, hostedRelayBytes, hostedEdgeBytes (what counts toward the included traffic), hourly: bool, series: [{start, directBytes, relayBytes, edgeBytes, otherBytes}] (days, or hours up to 48 h, empty ones between filled in), machines: [{id, name, bytes}] (top 5)}`
- `LocalFile {uri, name, size: int, folder?: bool}` (a folder, picked or shared, is listed when it is sent and arrives as a folder, as with `pb send`, on a computer or another phone)
- `InboxFile {id, name, size: int, receivedAt: String, fromMachine: String?, mime: String?, folder: String?, isFolder?: true, items?: int}` (`folder`: where on the phone it was saved, null while it is only in the app; `isFolder` with `items`: a folder and how many things it holds)
- `MachineInboxFile {id: String (16 hex), name, size: int, receivedAt: String, folder: bool, items: int}` (a file or folder in a machine's Inbox, at any depth, with its own id; `name` is the server's, shown only)
- `TeamInboxRequest {requestId, sourceMachineId, sourceMachineName, destinationMachineId, destinationMachineName ("a removed machine" when gone), files: [{name, size: int}] (empty when stored), fileCount: int, totalBytes: int, stored: bool, expiresAt: String, decisionGeneration: int}`
- `VpnState {state: "off"|"starting"|"on"|"stopping"|"error", message?: String, address?: "100.127.0.1", exit?: {id, alias, state} (the chosen exit node), privateDns?: String (Android Private DNS hostname, named with the VPN on or off: the app loads slowly or fails and machine names cannot resolve; the app says so at its top)}`

### Events (`type`)

- `vpn` → `VpnState`
- `terminal` → `{handle, state: "connecting"|"attached"|"reconnecting"|"closed"|"ended"|"failed", message?: String, path?: "direct"|"relay"|"wss", lastContact?: Int}`; `lastContact` (on `reconnecting` while the link is kept but silent) is when the machine was last heard, Unix ms, for a "Last contact Ns ago" count; `path` (on `attached`) is the carrier in use, end-to-end encrypted on each: `wss` is a relay over HTTPS 443
- `terminal.details` → `{handle, title, folder, running}`: what an open terminal shows, from its machine over the encrypted stream, now and at every change; plain text without control or direction characters. The tab is called by it unless a person named the terminal (`terminalLabel` in `mobile/lib/core/models.dart`)
- `transfer` → `{transferId, machineId ("" for a phone), appId?: String (the phone a send is for; it has no `path`), name, sent: int, size: int, state: "preparing"|"sending"|"waiting"|"done"|"failed"|"cancelled", message?: String, incoming?: bool, path?: "direct"|"relay"|"wss", paths?: [String]}`; `paths` (on `done` of a send to a machine) is where the machine put the files, in the order picked; `path` (on `sending` and `done` of a send) is the carrier in use; `incoming: true` is a file this device is receiving: one collected in the background has no cancel or retry; a `machines.inboxDownload` id takes both
- `maintenance` → `{on: bool, text?: String, expectedEnd?: String (RFC3339)}`: the server is under maintenance (503, code `maintenance`), or it is over (`on: false`, followed by `data.changed` for every list). Sent when a request is refused for it and again on `app.foreground {foreground: true}`, which also asks at once; otherwise the core asks after the server's Retry-After and keeps every other request quiet until then. A state, not a failure: the app shows the sentence across the top (the end in the phone's zone), keeps what it lists and stays signed in. A call refused meanwhile fails with code `maintenance` and no support reference. Go core (`cli/mobile/maintenance.go`)
- `transfers` → `{active: int, incoming: int, outgoing: int, sent: int, size: int, name?: String}`: what is moving right now over every send, download from a machine's Inbox and file received in the background together (`preparing`, `sending` and `waiting` count; `done`, `failed` and `cancelled` do not, and a background receive that is cut short is dropped when its run ends). `sent` and `size` are the sums of the active transfers' bytes (`size` is 0 for those whose size is not known yet); `name` is there only while `active` is 1. Sent when `active` changes and at most every 500 ms while bytes move. The Android foreground service (data sync) and its progress notification follow this event alone: start it when `active` goes above 0, update the notification from `sent`/`size`, stop it at 0. The per-transfer `transfer` events stay for the Files page
- `inbox` → `{}` (the inbox changed; reload)
- `share` → `{files: [LocalFile]}` (files shared into the running app; those shared before it listens wait for `share.pending`, never both)
- `open` → `{page: "files"}` (a file notification was tapped, sent once the app listens: show the Files page; the notice of a saved file opens that file instead. From Kotlin, `notify/FilesOpenActivity`, which is not exported)
- `server` → `{address}` (a `paperboat://server?address=…` link was opened, from a self-hosted console or anywhere else; sent once the app listens). The app shows the address and changes nothing until the person agrees: then `server.set`, which checks it. Signed in, it only says to sign out first
- `session` → `{signedIn: false, message: String}` (Paperboat confirmed it no longer accepts this device's sign-in: revoked in the console or by an administrator. The core has already stopped and removed the account as at sign-out, without asking the server again; the other saved accounts stay. Go to sign-in. Kotlin stops the VPN service and posts an account notification)
- `update` → `{message: String}` (once per core: the server refused this app version; every refused call fails with code `update_required` and a sentence to update the app)
- `reports` → `{allowed: bool}` (`reportsAllowed` changed: after a sign-in or a sign-out)
- `network` → `{online: bool}`
- `data.changed` → `{kinds: [String]}`: the server says the account's data moved; `kinds` are `machines`, `terminals`, `tunnels`, `files` (a file request arrived or changed state) and `preferences` (the terminal theme, the transfer mode); the app reads those again, quietly
- `workspace` → `{id, name, message?: String, error?: String}` (the selection changed; reload every list. `message` says why when the core switched on its own, e.g. the saved workspace is gone; `error` when the new workspace's machines could not be read)

### Native terminal view

Flutter `AndroidView(viewType: "paperboat/terminal", creationParams: {handle, fontSize: double, minFontSize: double, maxFontSize: double (the one range: pinch and the volume keys clamp to it), theme: {foreground, background, cursor, selection: 0xRRGGBB ints, palette: 16 ints}, volumeKeys: bool, bell: {sound, vibrate, notify, volume: 0..1, label}})`.
Native side attaches the view to the terminal model for `handle` (model survives view recreation).
Method channel `paperboat/terminal/<viewId>` for view-local calls: `setFontSize {size}`, `setTheme {foreground, background, cursor, selection, palette}` (the same map as the creation param),
`focus {}`, `copy {}` (copies selection, returns `{copied: bool}`), `paste {}` (pastes clipboard as bracketed paste
when the app enabled it), `selectAll {}`, `setModifiers {ctrl, alt, ctrlLock, altLock}` (a latch for the next typed key; a locked one stays on until turned off),
`sendKey {key}` (a named key: `up`, `down`, `left`, `right`, `home`, `end`, `pageUp`, `pageDown`, `esc`, `tab`, `insert`,
`delete`, `backspace`, `f1` to `f12`; encoded with the terminal's cursor mode and the latch), `sendText {text}`,
`setBell {sound, vibrate, notify, volume, label}` (the bell choice is the app's, one for every terminal; `label` names this
terminal in the notification, shown only while it is not on screen), `setVolumeKeys {on}` (volume up and down make the text
larger and smaller), `submit {text, enter}` (the composer: `text` as one paste, bracketed when the program asked for it, then Enter as its
own write when `enter`; at most 100000 characters), `search {text, step}` (`{total, index}`: marks a match on the screen or in its scrollback and
scrolls to it, `step` 0 the newest, 1 older, -1 newer; `index` counts from the newest; empty text ends it), `links {}` (`{links: [url]}`: the http and https links on the screen and in its scrollback, newest first,
each once, at most 200), `openLink {url}` (hands an http or https link to the system; error `cannot_open` when none can)
and `requestNotifications {}` (Android 13+ asks for the notification permission). The terminal is readable to a screen
reader: every non-blank row on screen is its own node (text, move by character, word or line, a "Copy line" action), new
output lines are announced, and scroll forward and backward move a page. The soft keyboard's Enter key is a plain Enter
(no Send action) and sends `\r`. The app-level channel `paperboat/terminal` carries `open {handle}` from the native side
when a bell notification is tapped; Dart brings that terminal forward.
The view calls Dart's `event` method with
`{type:"fontSize", size}` after a pinch zoom (Dart persists it) and `{type:"modifiers", ctrl, alt}` when a key used
the latch up.

## 2. Kotlin ↔ Go (gomobile, package `cloud.paperboat.core.Mobile`)

Go owns everything that touches the account, keys and the network; Kotlin owns OS objects (fds, consent, Keystore).

```go
type Platform interface {          // implemented in Kotlin
    SecretGet(ref string) (string, error)   // "" + nil when missing
    SecretSet(ref, value string) error
    SecretDelete(ref string) error
    Event(json string)                      // forwarded to the Dart events stream as is
    TerminalOutput(handle string, data []byte)
    TerminalReset(handle string)            // before a full replay
    TerminalHistory(handle string, data []byte) // the terminal again, with older output; replaces it when not scrolled up
    Interfaces() (string, error)            // JSON list of java.net.NetworkInterface: Android denies Go its own
    OpenFile(uri string) (int, error)       // a file of a picked folder, as a detached descriptor Go closes
}
func StartErrorReporting(dsn, release, dataDir string) // once, before New; sends nothing until New has decided (ReportsAllowed), which then reports the Go crash the last run left in dataDir or drops it
func New(dataDir, serverURL, deviceName string, p Platform) (*Core, error)
func (c *Core) ReportsAllowed() bool // reportsAllowed of core.init; Kotlin deletes the crash Sentry stored when false
func (c *Core) SetDevice(model, osVersion, appVersion string) // once, right after New: what the console's device page shows (PUT /v1/apps/{id}/device with each session)
func (c *Core) Call(method, argsJSON string) (string, error)   // the JSON methods of §1 handled in Go
func (c *Core) TerminalWrite(handle string, data []byte) error
func (c *Core) TerminalResize(handle string, cols, rows int) error
func (c *Core) SendFiles(machineID string, filesJSON string) (string, error) // files carry detached fds: [{fd,name,size}], a folder its list instead: {name, folder: [{path, uri ("" for a folder), size}]}; returns {transferId}
func (c *Core) SendFilesLater(machineIDsJSON, filesJSON string) (string, error) // the same, to computers that are offline; returns {transferIds}
func (c *Core) SendFilesToPhone(appID string, filesJSON string) (string, error) // the same, to another phone of the account
func (c *Core) StartVPN(fd int) error   // TUN fd already established by Kotlin (routes 100.127.0.0/16, dns 100.127.0.1)
func (c *Core) StopVPN()
func (c *Core) NetworkChanged(dnsServersCSV, privateDNS, iface string, network int64)  // underlying (non-VPN) network: DNS for forwarding; Private DNS hostname or ""; interface name and Network handle (0: none), so the peer engines rebind
func (c *Core) CACertificatePEM() (string, error)
func (c *Core) PlatformFailure(method, detail string) string // an unexpected Kotlin exception (detail = its class name only): reports it, returns its JSON error {"code","message","reference"} like any core error
```
Kotlin `TerminalModel` (terminal writer) exposes: `TerminalRegistry.model(handle): TerminalModel`,
`model.feed(ByteArray)`, `model.reset()`, and calls back `TerminalSink.write(ByteArray)` / `TerminalSink.resize(cols, rows)`,
which the core plugin routes to `Core.TerminalWrite/TerminalResize`.
