# Paperboat Android app: layer contract

Every layer change updates this file with its producers and consumers in the same commit.

- **Go core (gomobile)**: `cli/appcore/` (package `appcore`, Java package `cloud.paperboat.core`)
- **Android native: core plugin, VPN service, Keystore, share-in, manifest**:
  `app/android/app/src/main/kotlin/cloud/paperboat/app/{MainActivity.kt,core/,vpn/}`, `AndroidManifest.xml`
- **Android native: terminal view (libghostty-vt + JNI + Canvas)**:
  `app/android/app/src/main/kotlin/cloud/paperboat/app/terminal/`, `app/android/app/src/main/cpp/`,
  `app/native/libghostty-vt/`
- **Build and CI**: `app/android/**/*.gradle.kts`, `app/tools/`, `.github/actions/android-apk`,
  `.github/workflows/{pr,test,release}.yml`
- **Flutter UI**: `app/lib/`, `app/pubspec.yaml`, `app/assets/` (`assets/licenses/go.txt` is written by
  `app/tools/build-core.sh`)
- **Tests**: `app/test/`, `app/integration_test/`, `app/test_driver/`, `app/android/app/src/test/` (Kotlin),
  `app/native/test/` (C++), `cli/appcore/*_test.go`

applicationId / namespace: `cloud.paperboat.app`. App name: `Paperboat`. minSdk 33 (Android 13; gomobile
`-androidapi 33`), targetSdk/compileSdk 36.
Toolchain pins (in `.github/actions/android-apk` and `app/android/`): Flutter 3.50.3, AGP 9.3.1, Gradle 9.5.0, Kotlin
2.4.20, JDK 17, NDK 28.2.13676358, zig 0.17.0, gomobile v0.0.0-20261210021432-8278c22f72ca.
Server URL: build-time `--dart-define=PAPERBOAT_SERVER_URL=...` from the workflow's `vars.PAPERBOAT_DEFAULT_SERVER_URL`;
no domain literal anywhere in code (tools/checks/check_domains.py). Dart passes it to native in `core.init`.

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

- `core.init`
  - Args: `{serverUrl, reportingDsn, release}` (both from `--dart-define=PAPERBOAT_MOBILE_DSN`/`PAPERBOAT_RELEASE`;
    empty = no reporting)
  - Result: `{signedIn: bool, account?: Account, vpn: VpnState, serverUrl, customServer: bool, localDomains: [String]
    (empty until known), workspace?: {id, name, kind} (signed in only), updateRequired: bool (the server refused this
    app version), errorReports: bool (the core's last choice), reportsAllowed: bool (at least one account is signed in
    on this device and every one is on the build's own server; only then error reports go to Paperboat),
    reportsToServer: bool (the account in use is on a server of its own: error reports go there,
    `reporting.event`), notice?: String (what a stopped process was sending or sharing, said once)}`. Sends that failed
    and wait for Retry come again as `transfer` events
- `server.set`
  - Args: `{url}` (signed out only; an https origin, checked to answer `/v1/client-configuration`; `""` = the build's
    server)
  - Result: same as `core.init`; Kotlin reopens the core on the chosen server. Sign-out returns to the build's server
- `signIn.start`
  - Args: `{deviceName?: String}` (the name the person gave this device, at most 120 bytes without line breaks; absent
    or blank keeps the model name the app started with; it is sent as the sign-in's `client_label`, which every machine
    list shows)
  - Result: `{userCode, verificationUri, verificationUriComplete, expiresIn: int}` — Dart opens
    `verificationUriComplete` with `browser.open`
- `signIn.wait`
  - Args: `{}`
  - Result: `{account: Account}` when approved (while it waits Kotlin holds the process in the foreground with a
    "Signing in to Paperboat" notification, as Tailscale's login: type systemExempted with VPN consent, shortService
    before it; then Android 13+ is asked to allow notifications, so the account and VPN notices below can show). Errors:
    `access_denied`, `expired`, `cancelled`, `network`
- `signIn.cancel`
  - Args: `{}`
  - Result: `null`
- `signOut`
  - Args: `{}`
  - Result: `{accounts: int, message?: String}` (`accounts`: the accounts still signed in on this device; `message` when
    the server could not be told: the device is signed out anyway. The core moves to the account used last, or stays
    signed out in an empty slot; Kotlin then reopens the core, and wipes the Keystore only when `accounts` is 0. The
    server chosen with `server.set` is kept. First the account's machine names, addresses, routes and local domain stop
    answering; then it stops the VPN, closes terminals, cancels transfers, revokes this device's session on the server
    and wipes keys. A reply still in flight from `machines.list`, `terminals.list`, `tunnels.list`, `terminal.sessions`,
    `workspaces.list`, `machines.inbox`, `teamInbox.requests` or `teamInbox.transfers` fails with `signed_out`;
    `files.send` and `machines.inboxDownload` are refused with `signed_out` once signed out, keeping nothing)
- `accounts.list`
  - Args: `{}`
  - Result: `{items: [SavedAccount]}`: every account signed in on this device, most recently used first
- `account.switch`
  - Args: `{id}` (a `SavedAccount.id`; `""` = an empty slot to sign in one more account)
  - Result: `null` from the core; Kotlin, as for `server.set`: stops the VPN service, calls the core, reopens it (in the
    chosen slot) and answers `core.state` of the reopened core. The other accounts stay signed in. Errors:
    `invalid_request`, `not_found` (no longer signed in), `busy` (signing out)
- `account.hideEmail`
  - Args: `{}`
  - Result: `{on: bool}`: whether the console and this app show a stand-in for the account's email
- `account.setHideEmail`
  - Args: `{on: bool}`
  - Result: `{on}`: changes it for the account, in every browser and phone
- `reporting.set`
  - Args: `{on: bool}`
  - Result: `{on}`: error reports of the core on or off (the app's Settings switch, sent at every start and on change);
    kept in the app's storage so a start without the UI (the VPN) obeys it. Off: nothing is sent, and only a support
    reference the server gave is shown. Error `internal` when it could not be saved (it still applies until the app
    restarts)
- `reporting.event`
  - Args: `{type, file?, function?, line?: int, reference?}`
  - Result: `null`: an error of the app's own code, for the account's own server; the core sends its type and place,
    nothing else. Ignored unless `reportsToServer` and reports are on
- `app.foreground`
  - Args: `{foreground: bool}`
  - Result: `null`: tells the core whether the app is on screen. The core holds one long poll for the signed-in account
    (`POST /v1/account/events/wait`) and emits `data.changed` when something moved. The wait is also what says the phone
    is online: `false` with the VPN off stops it and says goodbye (`PUT /v1/apps/{id}/device {offline: true}`), with the
    VPN on it goes on for the inventory alone, which moves when a file waits for this phone; `true` asks at once for
    what moved meanwhile. A new core assumes foreground; Android says `false` itself when the VPN or a push opened it
    with no screen. Go core (`cli/appcore/account_events.go`), default branch
- `machines.list`
  - Args: `{}`
  - Result: `{machines: [Machine], localDomain: String?, refusedDomain: String?, workspace: String (id)}`:
    `refusedDomain` is a domain the chosen server uses that this phone does not take from it; computers and app machines
    in the server's order (online first, then by name), the phone in hand too; `workspace` is the workspace the rows are
    from; drop a reply whose `workspace` is not the current one. Error `conflict` when the workspace changed while
    loading, `signed_out` when the device signed out meanwhile (the same for the lists named under `signOut`)
- `exit.list`
  - Args: `{}`
  - Result: `{machines: [{id, alias, online}], selected?: {id, alias, state:
    "active"|"offline"|"not_allowed"|"sign_in_due"}}`
- `exit.set`
  - Args: `{machineId: String}` (`""`: none)
  - Result: `VpnState`; the running VPN takes the new routes (event `exit`, for Kotlin only)
- `service.wake`
  - Args: `{serviceId}`
  - Result: `null`: the publishing machine sends Wake-on-LAN; the server refuses who may not, and a host without a known
    MAC (codes `machine_offline`, `no_mac`)
- `services.list`
  - Args: `{machineId}`
  - Result: `{items: [{id, name, kind: "port"|"host_port" (an app on another device: by its name
    only)|"host"|"subnet"|"exit", host: String (the shown name), target, ports, portsChecking, noAccess, everyMachine,
    hostCount, mac ("" until learned), wakeState?: "waiting"|"on"|"no_answer"|"not_sent", wakeError?, address?: String
    (app IP), localAddress?: String (computer IP), devices?: [{name, target, ports, host?, address?, localAddress?}] (a
    subnet's), command? (an exit node's)}]}`: the console's Services list of that machine
    (`GET /v1/services?machine_id=`, its order), then the machine itself when it is offered as an exit node. Go core
    (`cli/appcore/services.go`)
- `machine.setDeviceType`
  - Args: `{machineId, deviceType: String}`
  - Result: `null`: `PATCH /v1/machines/{id}` with `{device_type}`; `deviceType` is one of the 12 ids in
    `shared/devicetype` (laptop, desktop, server, cloud, mac-mini, mac-studio, raspberry-pi, phone, linux, macos,
    windows, android) or `""` for Automatic (the machine's detected type). An id outside the list is `invalid_request`
    and never sent; the server's refusal (`forbidden`, `refused`) carries its own sentence naming the step. Then reload
    `machines.list`. Go core (`cli/appcore/machines.go`), passes through Kotlin's default branch
- `machine.rename`
  - Args: `{machineId, name: String, phone?: bool}`
  - Result: `{name}`: `PATCH /v1/machines/{id}` with `{alias}`, the name made a valid one first
    (`shared/machinename.Sanitize`; an app machine's, with `phone: true`, stays as typed) and answered as saved. A blank
    name or one the server does not allow (reserved) is `invalid_request`, a name another machine has is `refused`, and
    a person who may not manage the machine gets `forbidden`. Then reload `machines.list`. Go core
    (`cli/appcore/machines.go`), passes through Kotlin's default branch
- `workspaces.list`
  - Args: `{}`
  - Result: `{items: [Workspace], current: String (id)}`: every workspace of the account, Personal first, read unscoped.
    A selected workspace no longer listed falls back to Personal (a `workspace` event with `message`)
- `workspace.set`
  - Args: `{id}`
  - Result: `{current: {id, name, kind, role}}`: from now on every list, terminal, transfer, Files call and the VPN's
    names, addresses and routes are that workspace's (`?workspace=<id>` on each workspace request, as the console and
    `pb switch`). Open terminals close (`closed`, message "Switched to <name>; reopen this terminal there."), sends and
    downloads are cancelled (message "Switched to <name>; start this transfer again there."), live VPN flows are reset
    while the VPN stays on; received files keep arriving. Kept per account across restarts; default Personal. Errors:
    `invalid_request`, `not_found` (unknown or left), `company_sign_in` (the team needs company sign-in:
    `/login/team/<id>` on `console.url`, then ask `workspaces.list` until `ssoSignedIn`); when the new workspace's
    machines cannot be read the switch stands with an empty list and the error names that step. Then reload every list.
    A `terminal.open` that crosses a switch fails with `conflict` (open it again); a `files.send` or
    `machines.inboxDownload` started during one is either cancelled by it (with the message above) or runs wholly in the
    new workspace
- `terminal.sessions`
  - Args: `{machineId}`
  - Result: `{sessions: [TerminalSession]}`
- `terminals.list`
  - Args: `{machineId?, closed?: bool, q?, limit?: int (1-200, default 50), offset?: int}`
  - Result: `{sessions: [TerminalRow], total: int, nextOffset: int?}`: the console's Terminals list (open ones, or
    closed with `closed: true`), all machines or one; `nextOffset` is null on the last page. `terminals.list` and
    `tunnels.list` also return `workspace` (id), as `machines.list`
- `terminals.details`
  - Args: `{ids: [String]}` (1-200 ids of listed terminals)
  - Result: `{sessions: {<id>: {title, folder, running, attached?: int}}}`: what the terminals' machines say, read from
    each over the app's encrypted stream (one per machine, 8 machines at once, 3 s in all); the server only signs the
    question. A terminal whose machine did not answer is absent; `attached` is absent when this account may not know who
    is attached. The list shows its rows first
- `tunnels.list`
  - Args: `{machineId?, serviceId?: String (only those forwarding to that published app or device), ended?: bool, q?,
    cursor?, limit?}`
  - Result: `{items: [{id, name, url, target, files?: true (it shares files; then target is ""), state, status,
    machineId, access, endsAt?, pausedByPlan?}], total: int, nextCursor: String ("" on the last page)}`: every tunnel,
    or with `ended` those that ended; `name` is "" for one without a name; `url` is https, `host:port` for a tunnel of
    public TCP or UDP ports only, or "" (nothing to open; ended tunnels keep their former `url` as plain text); `state`
    active/paused/ended/deleted, `status` the server's summary code (a temporary tunnel: `ready`, `starting`,
    `origin_unavailable`, `owner_disconnected` or `expired`); `access` me/people/anyone/anyoneAddress/team; `endsAt`
    only when it ends by itself; `pausedByPlan` true when the Free plan's limit paused it
- `console.url`
  - Args: `{}`
  - Result: `{url}`: the web console's https address from the server's discovery answer (menu entries the app does not
    show itself open there with `browser.open`); error `not_found` when the server has none
- `server.features`
  - Args: `{}`
  - Result: `{features: [String], notice: String}`: what the account's server has beyond what every server has
    (`shared/serverfeature`). The app shows an entry for such a thing only when its name is there. `notice` says, once
    for these two versions, that the server is older than this app (else empty)
- `usage.get`
  - Args: `{period?: "billing"|"24h"|"7d"|"30d" (absent: the console's default), machine?: String (that machine alone,
    by resource)}`
  - Result: `{workspace, at: String, period: "billing"|"month"|"24h"|"7d"|"30d", periods: [String] (the ones to offer),
    included?: IncludedTraffic, includedError?: String, split?: {relayBytes, edgeBytes} (the included traffic's, over
    its own window), splitFailed?: true, traffic?: Traffic, trafficError?: String, noBilling?: true (the server answers
    that it has no billing: it sells no plans)}`: the console's Usage page as it works the numbers out
    (`GET /v1/billing/workspaces/…` and `GET /v1/usage`; `billing` is the included traffic's window, `month` the
    calendar month without one, the last 30 days by default when billing cannot be read). A part this account may not
    see (403), or the server does not have, is absent with no error; a part that could not be read is absent with its
    sentence, and the app keeps what it had. The call fails as a whole when neither could be read, or with `signed_out`
    / `update_required`. Go core (`cli/appcore/usage.go`), default branch
- `terminal.open`
  - Args: `{machineId, sessionId?: String, name?: String}`
  - Result: `{handle, sessionId, sessionName, named: bool (a person chose the name), platform}` (`platform`: the
    machine's, as in `Machine`; on `windows` the terminal resizes in ConPTY's way) — starts streaming into the native
    terminal model for `handle`; state via events
- `terminal.reconnect`
  - Args: `{handle}`
  - Result: `null`
- `terminal.close`
  - Args: `{handle}`
  - Result: `null` (detach; the session keeps running on the machine)
- `terminal.end`
  - Args: `{handle}`
  - Result: `null` (ends the session on the machine)
- `terminal.theme`
  - Args: `{}`
  - Result: `{id}`: the account's default terminal theme, a theme's id or `automatic`. A phone's own choice stays in the
    app and wins over it
- `terminal.setTheme`
  - Args: `{id}`
  - Result: `{id}`: changes the account's default, for every browser and phone without a choice of its own
- `terminal.notices`
  - Args: `{on: bool}`
  - Result: `null`: this phone's choice to be told about terminals, which the server follows
- `core.state`
  - Args: `{}`
  - Result: as `core.init` (Kotlin only)
- `inbox.path`
  - Args: `{}`
  - Result: `{path}`: the folder received files are kept in (Kotlin only)
- `terminal.input`
  - Args: `{handle, data: Uint8List}`
  - Result: `null` (extra-keys row; the native view sends typed keys itself)
- `files.pick`
  - Args: `{source?: "files"|"folder"}`
  - Result: `{files: [LocalFile]}` (system picker, or one folder of it; no permission; empty list if cancelled)
- `files.send`
  - Args: `{machineId, files: [LocalFile], accessMode?, people?, lifetimeHours?}`
  - Result: `{transferId}`; progress via events. With `accessMode` and `lifetimeHours` (as `machines.inboxShare`) it is
    a share: once the files arrived the core makes one link to them and puts it on `done`, so it needs no screen; more
    than one link takes is refused before anything is sent (`file_too_large`). A folder picked with `files.pick` stays
    readable until the process ends (Kotlin keeps the permission), because its files are opened one at a time. Four
    sends to machines and one to an app machine run at once, the rest wait (`waiting`); at most 100 are kept, failed
    ones that wait for Retry included
- `phones.list`
  - Args: `{}`
  - Result: `{phones: [{id, name, online: bool, lastSeenAt?: String, tags: [String], deviceType: String}]}`: the
    account's other app machines signed in with the app (the app machines of `GET /v1/machines` in the personal
    workspace, without this one). `online`: Paperboat is open on it, or its VPN is on. Go core
    (`cli/appcore/files_phones.go`), default branch
- `files.sendLater`
  - Args: `{machineIds: [String], files: [LocalFile]}`
  - Result: `{transferIds: [String]}`, one transfer for each computer, which takes files later (`canReceiveLater`). One
    of the account's own online machines gets the files once and sends them on, one computer after another, as `pb send`
    there does: into storage, or to a machine that keeps them up to 7 days; its copies go with the last send. `done`
    once they are kept, with a `message` that says where. Fails with the console's words when nothing can keep them
- `files.keepers`
  - Args: `{machineIds: [String], carrierId?: String}`
  - Result: `{keepers: [{id, stored?, holder?, holderId?, notAllowed?}]}`: what would keep files for these offline
    computers: storage, or the machine named `holder` (its id `holderId`, for `machines.inboxSend`); neither when
    nothing can (`notAllowed`: the team's policy `hold_files` does not let one). Asked for files that one of the
    account's online machines would send, or with `carrierId` for files that machine already has in its Inbox
- `files.sendToPhone`
  - Args: `{appId, files: [LocalFile]}`
  - Result: `{transferId}`; progress as `files.send`'s, with `appId` in place of a machine. A folder goes as to a
    computer and arrives as a folder. The files wait on one of the account's own online machines (never a team's) until
    that app machine collects them; `done` once the machine has them all, with a `message` naming that machine when the
    app is closed. The server refuses another account's app machine, a signed-out one and this device itself
- `files.cancel`
  - Args: `{transferId}`
  - Result: `null`
- `files.retry`
  - Args: `{transferId, accessMode?, people?, lifetimeHours?}`
  - Result: `null`. A share whose files arrived only makes its link again, with the new choices when given; one with
    `linkMade` waits for the link it has. Error `not_found` when the transfer is gone (cancelled, or dropped by a
    workspace switch or sign-out, even after the app last saw it)
- `inbox.list`
  - Args: `{}`
  - Result: `{files: [InboxFile], receiving: bool, error?: String, unsaved?: {count: int, message: String, fix:
    "folder"|"retry"}}`; `error` is why the last collection of files sent to this device failed (the path that failed
    and a support reference), gone once a collection connects again or the account signs out. Every received file is
    saved by itself to the folder chosen with `files.chooseSaveFolder`, else `Downloads/Paperboat` (a taken name gets a
    number), and leaves the app's own Inbox once it is there; the list holds the saved files (`folder` set; one deleted
    elsewhere on the phone drops out) and those still only in the app. `unsaved` counts the latter, says why, and names
    the fix: choose a folder, or try again (`inbox.saveAgain`). A folder sent to this phone is one item (`isFolder`,
    `items`). Hidden files are listed like any other; only Paperboat's own names at the top of the Inbox are left out
    (`cli/internal/inbox/owned_names.go`), and a received item of such a name is stored as the next numbered one. An
    `id` is a name, or for something inside a received folder its slash path
- `inbox.open`
  - Args: `{id}`
  - Result: `null` (system viewer, on the saved file, or the one still in the app)
- `inbox.share`
  - Args: `{ids: [String]}`
  - Result: `null` (system share sheet); a folder named shares every file in it
- `inbox.folder`
  - Args: `{id}`
  - Result: `{files: [InboxFile]}`: one level of a received folder, folders first, at most 1,000; error `not_found` when
    it is gone. Go core for a folder still in the app, **Kotlin** for a saved one
- `inbox.localFiles`
  - Args: `{ids: [String]}`
  - Result: `{files: [LocalFile]}`: received items as the send calls take them, a folder with `folder: true`. **Kotlin**
- `link.share`
  - Args: `{text}`
  - Result: `null`: offers `text` (a share link, at most 4096 characters) to another app in Android's share sheet.
    **Kotlin**
- `inbox.delete`
  - Args: `{id}`
  - Result: `null`: deletes the file, or the folder with everything in it, at any depth, from the folder it was saved
    to; error `file` when that folder cannot be reached
- `machines.inbox`
  - Args: `{machineId, q?}` (`q`: case-insensitive name filter, ≤160 bytes, no NUL)
  - Result: `{items: [MachineInboxFile], total: int, truncated: bool}`: the machine's newest 200 files, filtered by `q`
    in the core; `total` is the machine's file count, `truncated` = `total` > the files listed (a search may miss older
    files). List, download and delete go to the machine itself over the app's native stream (direct or relay, never an
    edge); the server only signs the stream and one single-use credential per operation
    (`POST /v1/machines/{id}/inbox/native`). A team owner or admin who manages a member's machine but has no file access
    to it gets `not_found` (fails closed). Errors: `machine_offline` (the server says it is offline),
    `machine_unavailable` (the machine turned off receiving files or could not open its Inbox: retry later; never shown
    as offline), `network` (no direct or relay path; the message names it), `machine_update_required`, `not_found`
- `machines.inboxDownload`
  - Args: `{machineId, fileId, name, folder?: true}`
  - Result: `{transferId}`: downloads into this device's Inbox (`inbox.list`) under a cleaned name (last path element,
    portable characters, ≤255 bytes; a hidden file keeps its dot; `.`, `..` and an empty name become `file`; a taken
    name, or one Paperboat uses for its own files, gets " (2)"). `fileId` is the id of any item, at any depth.
    `folder: true`: it is a folder, downloaded whole as a zip the machine makes, saved as `<name>.zip`; progress as
    `transfer` events with `incoming: true`; `files.cancel` and `files.retry` take the id. A failed download keeps the
    bytes it wrote in a hidden file in the Inbox and a retry asks the machine for the rest (`Range` with `If-Range` on
    the file's `ETag`, as the laptop Inbox resumes); a file that changed on the machine meanwhile, or a machine that
    sends no `ETag`, is downloaded whole again; Cancel, a workspace switch or sign-out delete the kept bytes. Two run at
    once, the rest wait. Failures arrive as a `failed` event (offline, over 2 GiB, no room on the device, stalled 30 s).
    The `done` event carries `inboxId`: the name the file was saved under, for `inbox.open` (a tap on a machine's file
    opens it once saved)
- `machines.inboxDelete`
  - Args: `{machineId, fileIds: [String] (1-200)}`
  - Result: `{deleted: [id], failed: [{id, code, message}]}`; an error only when nothing was deleted. Credentials are
    signed per 20 files, just before use, each chunk on its own native stream; a file whose credential the machine did
    not accept fails alone with `expired` (try again). After a machine-wide failure (offline, unreachable, signed out)
    the remaining files fail with it, without more calls
- `machines.inboxFolder`
  - Args: `{machineId, fileId}`
  - Result: as `machines.inbox`, with `leftOut?: true`: one level of the folder `fileId` (any folder's id, at any
    depth), folders first, at most 1,000. Every item has its own id, which every `machines.inbox…` call takes. Hidden
    files are listed like any other. Links are not listed; `leftOut` says the folder holds some
- `machines.inboxSend`
  - Args: `{machineId, fileIds: [String] (1-100), destinationId, sendId?, holderId?: String, phone?: true}`
  - Result: `{sendId, sends: [{id, state, sent?, size?, error?}]}`: the machine sends its files and folders to another
    machine itself, and goes on when the app is closed. Without `sendId` it starts them; with it, it says how far those
    are. `holderId` (from `files.keepers`) is the machine that keeps the files while the destination is offline; pass
    the same one when asking how far. `phone: true` says `destinationId` is another app machine of the account
    (`phones.list`): files and folders go the same way, the sending machine's `pb send` finds the app machine, and the
    answer and asking again are as for a computer (`sent`: the app has them, or the machine keeps them until Paperboat
    is open on it). `state`: `starting`, `sending`, `sent`, `failed` (`error`: pb send's code), `not_signed_in`, or
    `unknown` (no answer: ask again). Errors: `machine_offline`, `machine_unavailable`, `network`
- `files.shareRules`
  - Args: `{}`
  - Result: `{defaultAccess: "public"|"private"|"team" (the workspace's), signInRequired: bool (its plan signs people in
    to a public link, so the app does not offer one)}`; what cannot be read is `private` and `false`
- `machines.inboxShare`
  - Args: `{machineId, fileIds: [String] (1-100), bytes: int, accessMode: "public"|"private"|"team", people?: String
    (emails and *@domain that can open a private one after signing in), lifetimeHours: 1|8|24}`
  - Result: `{id (of the tunnel), url, expiresAt, access: "me"|"people"|"anyone"|"team"|"rules" (who can open it, as in
    `tunnels.list`)}`: a share link (a temporary tunnel; one file opens itself, a folder or several items as a page)
    like the console's Share link; the core waits up to 30 s for the edge to route it. `url` is https. `bytes` is their
    size as far as the list says it (a folder's is not known): more than the server's `shared_file_max_bytes` is refused
    before the server is asked. Errors: `machine_offline`, `not_found`, `file_too_large`, `forbidden`, `busy` (not ready
    yet: try again)
- `teamInbox.requests`
  - Args: `{}`
  - Result: `{requests: [TeamInboxRequest]}`: every pending request addressed to the user ("Waiting for you")
- `teamInbox.decide`
  - Args: `{requestId, decision: "approve"|"decline", expectedGeneration: int}`
  - Result: `TeamInboxRequest` (updated). Errors: `conflict` (changed or already answered: refresh), `expired`,
    `forbidden`, `not_found`
- `teamInbox.transfers`
  - Args: `{}`
  - Result: `{transfers: [{requestId, fileCount, sourceMachineName, destinationMachineName, committedBytes, totalBytes,
    state: "sending"|"paused"|"failed", pauseReason?, holderName?, outgoing: bool, canCancel: bool, phoneId?}]}`: the
    console's Transfers list (approved requests the user sends or receives, failed ones until they expire). Files kept
    until their computer is back are `paused` with `pauseReason` `waiting_app` (files on their way to the user's app
    machine `phoneId`, whatever the workspace), `waiting_app_overdue` (it has not collected them),
    `waiting_app_holder_offline` (the machine that keeps them is off), `waiting_uploading`, `waiting_approval`,
    `waiting_holder_offline`, `waiting_holder_signed_out`, `waiting_destination_offline`,
    `waiting_destination_starting`, `waiting_delivering` or `waiting_storage`; `holderName` is the machine that keeps
    them, empty for storage
- `teamInbox.files`
  - Args: `{ids: [String]}` (1-200 ids of listed requests or transfers)
  - Result: `{files: {<id>: [{name, size}]}}`: the file names, which Paperboat's servers hold only sealed: the user's
    machine the files go to (or come from) opens the list and answers over the app's encrypted stream. A request whose
    machine did not answer is absent. The lists show their rows first
- `teamInbox.cancel`
  - Args: `{requestId, phoneId?: String}`
  - Result: `null`: takes back a send that waits for an app machine (`canCancel`); its files are deleted where they wait
- `files.transferMode`
  - Args: `{}`
  - Result: `{mode: "automatic"|"unlimited"}`
- `files.setTransferMode`
  - Args: `{mode: "automatic"|"unlimited"}`
  - Result: `{mode}`; another mode: `invalid_request`
- `vpn.start`
  - Args: `{}`
  - Result: `VpnState` (Android 13+: Kotlin first asks to allow notifications, once per tap, and goes on whatever the
    answer; then the system consent dialog if needed; error `vpn_denied`)
- `vpn.stop`
  - Args: `{}`
  - Result: `VpnState`
- `vpn.state`
  - Args: `{}`
  - Result: `VpnState`
- `ca.info`
  - Args: `{}`
  - Result: `{fingerprint: String, installed: bool?}` (`installed` null when unknown)
- `ca.save`
  - Args: `{}`
  - Result: `{fileName}` — writes `Paperboat-local-CA.crt` to Downloads
- `settings.openSecurity`
  - Args: `{}`
  - Result: `null` (opens Android "Encryption & credentials" / security settings)
- `browser.open`
  - Args: `{url}`
  - Result: `null` (ACTION_VIEW). https anywhere; plain http only to a machine: a name under `localDomain` or a
    100.127.x.y address. The page `signIn.start` returned opens in a Custom Tab in the app's task, and when
    `signIn.wait` succeeds the app comes back over it (as Tailscale's login). A machine's "Open in browser" (its
    details, and its ⋮ menu) opens `<dnsName>` here, over https once the certificate is installed: the VPN gateway's
    page of that machine, with its Published services and All ports (`cli/appcore/gateway.go`; a page opened over http
    links over http)
- `share.pending`
  - Args: `{}`
  - Result: `{files: [LocalFile]}` files shared into the app from another app, then cleared
- `app.info`
  - Args: `{}`
  - Result: `{version, build, serverUrl, deviceName}`
- `device.rename`
  - Args: `{deviceName}`
  - Result: `{name}`: `PATCH /v1/machines/{own machine id}` with `{alias}`; a blank or too long name is
    `invalid_request` and never sent. Go core (`cli/appcore/device_name.go`), passes through Kotlin's default branch
- `about.info`
  - Args: `{}`
  - Result: `{commit, privacyUrl, privacyError?}`: the core's source revision and the privacy policy address from the
    server's discovery (`privacy_url`; `""` when the server sets none; `privacyError` is why it could not be asked). Go
    core, passes through Kotlin's default branch
- `report.send`
  - Args: `{}`
  - Result: `{reference, next}` (`next`: the sentence `pb bugreport` prints, who gets the reference): makes the redacted
    diagnostic bundle `pb bugreport` makes (the failures the core recorded, app version, VPN on/off), uploads it with
    the signed-in account and answers its `support_…` reference; no copy stays on the device. Errors `signed_out`,
    `network`, `internal`. Go core (`cli/appcore/diagnostics.go`), default branch
- `permissions.status`
  - Args: `{}`
  - Result: `{notifications: bool?, batteryUnrestricted: bool?}`: `NotificationManagerCompat.areNotificationsEnabled()`
    and `PowerManager.isIgnoringBatteryOptimizations(packageName)`; null when Android cannot tell. **Kotlin**
- `settings.open`
  - Args: `{page: "app"|"notifications"|"battery"|"vpn"|"network"}`
  - Result: `null`: `ACTION_APPLICATION_DETAILS_SETTINGS` for the package, `ACTION_APP_NOTIFICATION_SETTINGS`
    (`EXTRA_APP_PACKAGE`), `ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS` (the list), `ACTION_VPN_SETTINGS`,
    `ACTION_WIRELESS_SETTINGS` (Network & internet, where Private DNS is); each falls back to `ACTION_SETTINGS`.
    **Kotlin**
- `inbox.saveAgain`
  - Args: `{}`
  - Result: `null`: tries again to save the files that are still only in the app; an `inbox` event follows
- `files.saveFolder`
  - Args: `{}`
  - Result: `{name: String?}`: the folder received files are saved to: its name, null for `Downloads/Paperboat`
- `files.chooseSaveFolder`
  - Args: `{}`
  - Result: `{name: String?}`: Android's folder picker (access kept across restarts); cancelling keeps the folder there
    was. Error `unavailable` (no picker, Android TV)
- `files.resetSaveFolder`
  - Args: `{}`
  - Result: `{name: null}`: back to `Downloads/Paperboat`
- `screen.protect`
  - Args: `{key: String, level: "secure"|"recents"|"off"}`
  - Result: `null`: while any key is `secure` the screen is out of screenshots, recordings and recents (FLAG_SECURE: the
    sign-in code); `recents` hides only the recents thumbnail on Android 13+ (the terminal), FLAG_SECURE before. Keys
    are independent; `off` drops one. Error `invalid_request` for another level

While the VPN is on, `PaperboatVpnService` shows an ongoing notification (title "Paperboat VPN is on", text "<workspace>
· Connecting|Reconnecting", or the workspace alone when connected, tap opens the app, action "Disconnect"; after the VPN
goes off a silent, dismissible "Paperboat VPN is off" with "Connect" on the same id, except after sign-out or a revoked
session) and `PaperboatTileService` is a Quick Settings tile. Both read `VpnStatus`, fed by the `vpn` and `network`
events (reconnecting = the device's own network is down), and both stop the VPN through `PaperboatVpnService.stop` like
`vpn.stop`; no new Dart or core surface.

Notification channels (Kotlin only, from the events above): `vpn` (the ongoing VPN notification), `transfers` (one
progress notification, from the `transfers` event alone: a dataSync foreground service holds the process while
`active` > 0, so transfers survive the app going to the background; "Sending/Receiving <name>" when one moves,
"Sending/Receiving/Moving <n> files" otherwise, the bar from `sent`/`size`), `files` (each `done` or `failed` transfer
while the app is not on screen: "Sent <name>", "Could not send/receive/share <name>" + message; "The link to <name> is
ready", where a tap opens the link; "Received <name>" + "Saved to <folder>" once the file is in the phone's folder,
where a tap opens the file, or "Received files are only in Paperboat" + why), `account` (a `session` event with
`signedIn: false` while the VPN is on or the app is in the background, and an always-on VPN start while signed out),
`health` (the VPN could not start). Under always-on lockdown the account and health notices also say the phone has no
internet until the VPN is on and offer Android's VPN settings. A `session` event with `signedIn: false` also stops a
running VPN.

When the server is older than the app, every failure its age can cause (a missing endpoint, a request or answer one of
them cannot read, a failure inside it) carries one more sentence that says so. Nothing is blocked.

### Types (all Maps, snake-free camelCase keys)

- `Account {id, email, displayName}`
- `SavedAccount {id (the account's slot on this device), accountId (the account's own id), email, displayName,
  serverUrl, customServer: bool, current: bool}`
- `Workspace {id ("personal" or the team slug), name, kind: "personal"|"team", role, ssoRequired?: bool, ssoSignedIn?:
  bool (with ssoRequired)}`
- `Machine {id, alias, online: bool, state: String ("online"|"offline"|"pending"|"disconnected"|"revoked"), platform:
  String, address: String? ("100.127.x.y"), localAddress: String? ("127.100.x.y"), dnsName: String?, lastSeenAt: String?
  (RFC3339), canTerminal: bool, canReceiveFiles: bool, canReceiveLater: bool (not now, offline or starting, but files
  can wait for it), canShare: bool (it takes files now and can serve them under a link), terminalBlocked/filesBlocked:
  String (""|"offline"|"not_allowed": access rules, changed in the console by an owner/admin|"starting": Paperboat has
  just started there), ownerAccount: String (the owning account's id, `""` when none: "shared with you" is not
  team-owned and owned by another account), teamOwned: bool (a team owns it: the app shows the team’s name as Owner),
  canManage: bool (the user manages the machine), canMaintain: bool (the user may change the machine, as its manager or
  because the team lets them look after it: only then the app offers Change icon), deviceType: String (the effective
  icon id, `""` unknown), deviceTypeDetected: String (what the machine reported, `""` unknown), deviceTypeOverride:
  String? (the person's choice, null = Automatic), tags: [String] (`tag:<name>`, of the workspace's policy; `[]` or null
  when none), phone?: {own: bool (the phone in hand), model: String, osVersion: String} (only on app machines, whose row
  has id, alias, online, state, platform, deviceType, deviceTypeDetected, deviceTypeOverride, canManage, version,
  lastSeenAt and tags)}`
- `TerminalSession {id, name, named: bool, createdAt: String?}` (`terminal.sessions`: the machine's open sessions, to
  resume one)
- `TerminalRow {id, name, named: bool, machineId, machine: String (alias), state
  ("running"\|"unavailable"\|"closing"\|"closed"), createdAt, lastActiveAt?, shared: bool (someone else's, shared with
  you)}` (`terminals.list`)
- `IncludedTraffic {usedBytes: int, ownEdges: bool (no limit, and nothing below), amountBytes?: int, throttled?: bool,
  throttleMbit?: number, relayMbit?: number, resetsAt?: String, seats?: int, perSeatBytes?: int, nearly?: bool (slowed
  or 80% used), canBuy?: bool, granted?: bool}`
- `Traffic {approximate: bool (direct traffic only partly measured), hourly: bool, views: {all: TrafficView, managed?:
  TrafficView, self_hosted?: TrafficView}}` (the last two when relays and edges can be chosen: with billing, or once the
  workspace's own carried something)
- `TrafficView {totalBytes, sentBytes (download), receivedBytes (upload), directBytes, relayBytes, edgeBytes,
  otherBytes, series: [{start, directBytes, relayBytes, edgeBytes, otherBytes}] (every day of the window, or every hour
  of one up to 48 h), rows: [{id, name, kind, upBytes, downBytes, directBytes, relayBytes, edgeBytes}]}` (rows:
  machines, `id` empty when removed and `name` is the tunnel's name or empty for Removed machine; with `machine`, its
  resources; most first)
- `LocalFile {uri, name, size: int, folder?: bool}` (a folder, picked or shared, is listed when it is sent and arrives
  as a folder, as with `pb send`, on a computer or another app machine)
- `InboxFile {id, name, size: int, receivedAt: String, fromMachine: String?, mime: String?, folder: String?, isFolder?:
  true, items?: int}` (`folder`: where on this device it was saved, null while it is only in the app; `isFolder` with
  `items`: a folder and how many things it holds)
- `MachineInboxFile {id: String (16 hex), name, size: int, receivedAt: String, folder: bool, items: int, from: String}`
  (a file or folder in a machine's Inbox, at any depth, with its own id; `name` is the server's, shown only)
- `TeamInboxRequest {requestId, senderName, sourceMachineId, sourceMachineName, destinationMachineId,
  destinationMachineName ("a removed machine" when gone), files: [{name, size: int}] (empty when stored), fileCount:
  int, totalBytes: int, stored: bool, expiresAt: String, decisionGeneration: int}`
- `VpnState {state: "off"|"starting"|"on"|"stopping"|"error", message?: String, address?: "100.127.0.1", exit?: {id,
  alias, state} (the chosen exit node), privateDns?: String (Android Private DNS hostname, named with the VPN on or off:
  the app loads slowly or fails and machine names cannot resolve; the app says so at its top)}`

### Events (`type`)

- `vpn` → `VpnState`
- `terminal` → `{handle, state: "connecting"|"attached"|"reconnecting"|"closed"|"ended"|"failed", message?: String,
  path?: "direct"|"relay"|"wss", lastContact?: Int}`; `lastContact` (on `reconnecting` while the link is kept but
  silent) is when the machine was last heard, Unix ms, for a "Last contact Ns ago" count; `message` on `attached` is
  shown until the next `attached` without one (keys typed while disconnected were not sent); `path` (on `attached`) is
  the carrier in use, end-to-end encrypted on each: `wss` is a relay over HTTPS 443
- `terminal.details` → `{handle, title, folder, running}`: what an open terminal shows, from its machine over the
  encrypted stream, now and at every change; plain text without control or direction characters. The tab is called by it
  unless a person named the terminal (`terminalLabel` in `app/lib/core/models.dart`)
- `transfer` → `{transferId, machineId ("" for an app machine), appId?: String (the app machine a send is for; it has no
  `path`), name, sent: int, size: int, state: "preparing"|"sending"|"waiting"|"done"|"failed"|"cancelled", message?:
  String, incoming?: bool, received?: true, path?: "direct"|"relay"|"wss", share?: true, link?: (what
  `machines.inboxShare` answers), linkMade?: true}`; `share` marks a send that ends in a link: `link` is on its `done`,
  and `linkMade` on others once the link exists but nobody can open it yet; `path` (on `sending` and `done` of a send)
  is the carrier in use; `incoming: true` is a file coming to this device; with `received: true` it is one collected in
  the background (the Inbox's Receiving), which has no cancel or retry; without it a `machines.inboxDownload`, which
  takes both
- `push.missing` → `{}`: the server has no address to wake this phone at (`GET /v1/app-deliveries`
  `push_address_missing`). Kotlin takes it and registers with the push service again, without unregistering first
  (`notify/Wake.kt`); at most once a minute, then ever less often. Go core (`cli/appcore/wake.go`)
- `maintenance` → `{on: bool, text?: String, expectedEnd?: String (RFC3339)}`: the server is under maintenance (503,
  code `maintenance`), or it is over (`on: false`, followed by `data.changed` for every list). Sent when a request is
  refused for it and again on `app.foreground {foreground: true}`, which also asks at once; otherwise the core asks
  after the server's Retry-After and keeps every other request quiet until then. A state, not a failure: the app shows
  the sentence across the top (the end in the phone's zone), keeps what it lists and stays signed in. A call refused
  meanwhile fails with code `maintenance` and no support reference. Go core (`cli/appcore/maintenance.go`)
- `transfers` → `{active: int, incoming: int, outgoing: int, sent: int, size: int, name?: String}`: what is moving right
  now over every send, download from a machine's Inbox and file received in the background together (`preparing`,
  `sending` and `waiting` count; `done`, `failed` and `cancelled` do not, and a background receive that is cut short is
  dropped when its run ends). `sent` and `size` are the sums of the active transfers' bytes (`size` is 0 for those whose
  size is not known yet); `name` is there only while `active` is 1. Sent when `active` changes and at most every 500 ms
  while bytes move. The Android foreground service (data sync) and its progress notification follow this event alone:
  start it when `active` goes above 0, update the notification from `sent`/`size`, stop it at 0. The per-transfer
  `transfer` events stay for the Files page
- `inbox` → `{}` (the inbox changed; reload)
- `share` → `{files: [LocalFile]}` (files shared into the running app; those shared before it listens wait for
  `share.pending`, never both)
- `open` → `{page: "files"}` (a file notification was tapped, sent once the app listens: show the Files page; the notice
  of a saved file opens that file instead. From Kotlin, `notify/FilesOpenActivity`, which is not exported);
  `{page: "terminal", machineId, id, name, workspace}` (a terminal notification was tapped)
- `terminal.attention` → `{terminals: [{id, since, machineId, machine, name, state, workspace, program?, message?}]}`
  (the terminals that need their person or finished long work, whenever that list changes; Kotlin posts the
  notifications)
- `server` → `{address}` (a `paperboat://server?address=…` link was opened, from a self-hosted console or anywhere else;
  sent once the app listens). The app shows the address and changes nothing until the person agrees: then `server.set`,
  which checks it. Signed in, it only says to sign out first
- `session` → `{signedIn: false, message: String}` (Paperboat confirmed it no longer accepts this device's sign-in:
  revoked in the console or by an administrator. The core has already stopped and removed the account as at sign-out,
  without asking the server again; the other saved accounts stay. Go to sign-in. Kotlin stops the VPN service and posts
  an account notification)
- `update` → `{message: String}` (once per core: the server refused this app version; every refused call fails with code
  `update_required` and a sentence to update the app)
- `reports` → `{allowed: bool, toServer: bool}` (`reportsAllowed` or `reportsToServer` changed: after a sign-in or a
  sign-out)
- `network` → `{online: bool}`
- `data.changed` → `{kinds: [String]}`: the server says the account's data moved; `kinds` are `machines`, `terminals`,
  `tunnels`, `files` (a file request arrived or changed state) `preferences` (the terminal theme, the transfer mode,
  whether the email is hidden) and `workspaces` (a call was refused with `company_sign_in`: a team's company sign-in has
  run out); the app reads those again, quietly
- `workspace` → `{id, name, message?: String, error?: String}` (the selection changed; reload every list. `message` says
  why when the core switched on its own, e.g. the saved workspace is gone; `error` when the new workspace's machines
  could not be read)

### Native terminal view

Flutter `AndroidView(viewType: "paperboat/terminal", creationParams: {handle, fontSize: double, minFontSize: double,
maxFontSize: double (the one range: pinch and the volume keys clamp to it), theme: {foreground, background, cursor,
selection: 0xRRGGBB ints, palette: 16 ints}, volumeKeys: bool, covered: int (pixels at the bottom under the keyboard),
bell: {sound, vibrate, notify, volume: 0..1, label}})`. Native side attaches the view to the terminal model for `handle`
(model survives view recreation). Method channel `paperboat/terminal/<viewId>` for view-local calls:
`setFontSize {size}`, `setTheme {foreground, background, cursor, selection, palette}` (the same map as the creation
param), `setCovered {px}`, `focus {}`, `copy {}` (copies selection, returns `{copied: bool}`), `paste {}` (pastes
clipboard as bracketed paste when the app enabled it), `selectAll {}`, `setModifiers {ctrl, alt, ctrlLock, altLock}` (a
latch for the next typed key; a locked one stays on until turned off), `sendKey {key}` (a named key: `up`, `down`,
`left`, `right`, `home`, `end`, `pageUp`, `pageDown`, `esc`, `tab`, `insert`, `delete`, `backspace`, `f1` to `f12`;
encoded with the terminal's cursor mode and the latch), `sendText {text}`,
`setBell {sound, vibrate, notify, volume, label}` (the bell choice is the app's, one for every terminal; `label` names
this terminal in the notification, shown only while it is not on screen), `setVolumeKeys {on}` (volume up and down make
the text larger and smaller), `search {text, step}` (`{total, index}`: marks a match on the screen or in its scrollback
and scrolls to it, `step` 0 the newest, 1 older, -1 newer; `index` counts from the newest; empty text ends it),
`links {}` (`{links: [url]}`: the http and https links on the screen and in its scrollback, newest first, each once, at
most 200), `openLink {url}` (hands an http or https link to the system; error `cannot_open` when none can) and
`requestNotifications {}` (Android 13+ asks for the notification permission). The terminal is readable to a screen
reader: every non-blank row on screen is its own node (text, move by character, word or line, a "Copy line" action), new
output lines are announced, and scroll forward and backward move a page. The soft keyboard's Enter key is a plain Enter
(no Send action) and sends `\r`. The app-level channel `paperboat/terminal` carries `open {handle}` from the native side
when a bell notification is tapped; Dart brings that terminal forward. The view calls Dart's `event` method with
`{type:"fontSize", size}` after a pinch zoom (Dart persists it) and `{type:"modifiers", ctrl, alt}` when a key used the
latch up.

## 2. Kotlin ↔ Go (gomobile, package `cloud.paperboat.core.appcore.Appcore`)

Go owns everything that touches the account, keys and the network; Kotlin owns OS objects (fds, consent, Keystore).

```go
type Platform interface {          // implemented in Kotlin
    SecretGet(ref string) (string, error)   // "" + nil when missing
    SecretSet(ref, value string) error
    SecretDelete(ref string) error
    Event(json string)                      // forwarded to the Dart events stream; Kotlin keeps push.missing itself
    TerminalOutput(handle string, data []byte)
    TerminalReset(handle string)            // before a full replay
    // the terminal again, with older output; replaces it when not scrolled up
    TerminalHistory(handle string, data []byte)
    Interfaces() (string, error)            // JSON list of java.net.NetworkInterface: Android denies Go its own
    OpenFile(uri string) (int, error)       // a file of a picked folder, as a detached descriptor Go closes
}
// once, before New; sends nothing until New has decided (ReportsAllowed), which then reports the Go crash the last run
// left in dataDir or drops it
func StartErrorReporting(dsn, release, dataDir string)
func New(dataDir, serverURL, deviceName string, p Platform) (*Core, error)
func (c *Core) ReportsAllowed() bool // reportsAllowed of core.init; Kotlin deletes the crash Sentry stored when false
// once, right after New: what the console's device page shows (PUT /v1/apps/{id}/device with each session)
func (c *Core) SetDevice(model, osVersion, appVersion string)
func (c *Core) Call(method, argsJSON string) (string, error)   // the JSON methods of §1 handled in Go
func (c *Core) TerminalWrite(handle string, data []byte) error
func (c *Core) TerminalResize(handle string, cols, rows int) error
// size the terminal to this view, when another window holds the size
func (c *Core) TerminalFit(handle string) error
func (c *Core) TerminalVisible(handle string, visible bool) error // whether the terminal is on the screen
func (c *Core) Close()                                            // stops everything, when the process ends
// files carry detached fds: [{fd,name,size}], a folder its list instead: {name, folder: [{path, uri ("" for a folder),
// size}]}; returns {transferId}
func (c *Core) SendFiles(machineID string, filesJSON string) (string, error)
// SendFiles that ends in one link
func (c *Core) SendFilesToShare(machineID, filesJSON, accessMode, people string, lifetimeHours int64) (string, error)
// the same, to computers that are offline; returns {transferIds}
func (c *Core) SendFilesLater(machineIDsJSON, filesJSON string) (string, error)
// the same, to another app machine of the account
func (c *Core) SendFilesToPhone(appID string, filesJSON string) (string, error)
func (c *Core) StartVPN(fd int) error   // TUN fd already established by Kotlin (routes 100.127.0.0/16, dns 100.127.0.1)
func (c *Core) StopVPN()
// underlying (non-VPN) network: DNS for forwarding; Private DNS hostname or ""; interface name and Network handle (0:
// none), so the peer engines rebind
func (c *Core) NetworkChanged(dnsServersCSV, privateDNS, iface string, network int64)
func (c *Core) CACertificatePEM() (string, error)
// an unexpected Kotlin exception (detail = its class name only): reports it, returns its JSON error
// {"code","message","reference"} like any core error
func (c *Core) PlatformFailure(method, detail string) string
```
Kotlin `TerminalModel` (terminal writer) exposes: `TerminalRegistry.model(handle): TerminalModel`,
`model.feed(ByteArray)`, `model.reset()`, `model.history(ByteArray)`, and calls back `TerminalSink.write(ByteArray)`,
`resize(cols, rows)`, `fit()` and `visible(on)`, which the core plugin routes to
`Core.TerminalWrite/TerminalResize/TerminalFit/TerminalVisible`.

Calls Kotlin makes through `Core.Call` by itself; Dart has no part in them:

- `vpn.routes`
  - Args: `{}`
  - Result: `{routes: [CIDR]}` for the TUN: the machines' range, and with an exit node every public address (Kotlin
    only)
- `push.key`
  - Args: `{}`
  - Result: `{key: String}`: the server's key the app registers with at Google Play services, `""` when the server wakes
    no app machines. Called from `Wake.kt`, as the next two
- `push.address`
  - Args: `{address, key}`
  - Result: `null`: reports the address Play services gave the app for `key` (`PUT /v1/apps/{own id}/device`); ignored
    when `key` is not the open server's. After a failed try it goes on in the background
- `push.wake`
  - Args: `{}`
  - Result: `null`: looks for files sent to this device at once; answers when they are being collected (the `transfers`
    event came before), or after 45 seconds without the server
