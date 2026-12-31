# Console notes

Open findings about control-plane contracts the console depends on.

## `shared` on machines does not mean "shared with you"

`GET /v1/machines` items carry `shared: boolean`, but the server sets it when the machine is
bound to a team (`team_resource_bindings`, or `owner_team_id` set), not when someone else
owns it.

- Source: `paperboat-server/internal/usermachines/shared_access.go` (`machine.Shared = …` from
  the `team_resource_bindings` query) and `service.go` (`m.Shared = true` for team-owned rows).
- Effect: the first console build labeled the user's own team-bound machines "Shared with you".
- Console fix: ownership is derived from `owner_account` vs. `GET /v1/me` `id`, and
  `owner_team_id` for team machines (`machineOwner` in `lib/api.ts`). `shared` is not read.
- Server follow-up: rename the field to what it means (for example `team_bound`) or add an
  explicit viewer-relative field, and update producers, consumers and tests together.

## Other contract gaps

- **Team `suspended` is not in OpenAPI.** `GET /v1/teams/{id}` returns `suspended`, but `TeamTeam` omits it, so
  `lib/teams.ts` adds it by hand; the Team page shows a recovery notice from it.

- **An endpoint the server does not have answers 404 `not_on_this_server`** (an older server, or one without that
  feature). What a server has is `features` in `GET /v1/client-configuration`: show or offer an optional thing only when
  its name is there.

- **API answers are checked at the boundary** (W-08). `lib/api-schema.d.ts` (types) and
  `lib/api-responses.generated.json` (the shape of each answer's `data`) are generated from
  `server/docs/openapi.json` (`bun run api:types`, `bun run api:responses`); `bun run api:check` in `check` fails when
  either is stale. `api()` and the other readers call `checked()` (`lib/api-validate.ts`): unknown fields are ignored,
  a wrong type or a missing required field throws `ApiError` `invalid_response` naming the operation and field (the
  server prefetch drops such an answer so the browser shows the same error). Enums and limits are not checked, so
  new server values do not break pages. `scripts/check-api-shapes.ts` reads every documented parameterless GET through
  the live console and validates it: it found `os_boot_id` and `tags` wrong in the document on 2026-11-16. Answers
  with no documented shape (`data` typed as anything) are not checked. Response types are the document's
  (`Schemas[...]`, `Data<path, method>`); nothing is hand-written except console-only wrappers. The
  console checks answers against the main branch's document, so deploy the server before the console that needs it.

- **No bandwidth limit.** `GET /v1/usage` reports bytes but no plan cap exists, so the
  Bandwidth card shows usage only.
- **Machine limit is not shown.** Free accounts allow 100 machines, so the home card shows the
  machine count and how many are online instead of "of N" (`machine_limit` stays unused).
- **Adding machines to a team** (interim, see "Teams" below) shares one of your personal
  machines: `POST /v1/teams/{team}/machines` `{operation_id, expected_generation, machine_id,
  action: "share"}`, fenced by `generation` from `GET /v1/teams/{team}`. Sharing alone grants
  no access (`team_machine_grants` decide it): the confirmation's "Set access" opens the team's Machine access. "Share" on the
  machine and "Share a machine you already have" in the team are one dialog (`components/share-machine-dialog.tsx`).
- **Sign-in return path.** The server only signs `return_to` values under `/dashboard`
  (`validDashboardReturnTo` in `internal/auth/auth.go`). The console keeps its own
  `pb-return` cookie instead.
- **Adding a computer.** Three ways, one result. The dashboard "Add machine" dialog picks a
  workspace and shows one command with a pairing token (`POST /v1/machine-enrollments` with
  `workspace`). The installer without a token, and `pb login`, open `/cli/authorize?code=`: the
  page shows "<name> (<os>) wants to join your Paperboat account", a workspace picker (the
  `/v1/workspaces` list: Personal and every team you belong to) and Add. Approving
  (`POST /v1/auth/device/requests/{code}/approve` with `workspace_id`) makes the server mint the same
  enrollment and hand it only to that computer's login, which pairs automatically. A computer that is
  already added (the request carries `enrolled_machine`) only signs in again and shows where it lives.
  The logout-return page does not exist in the console yet.
- **Machine list paging.** The console requests one page of 200 machines; past that the table
  says "Showing 200 of N" and typing searches the whole workspace on the server (`?q=`).
- **Machine hostname.** The payload carries no hostname; the console builds `<alias>.<domain>` from
  `local_access_base_domain` in `GET /v1/client-configuration` (`clientConfigQuery`, no domain is
  hardcoded) and, first, from the workspace's own domain (see "Machine domains"). The same response gives `installer_base_url` for the self-host install command.
- **Updates are personal only.** `GET /v1/machines/update-summary` uses the personal workspace,
  so team machines show no update state. Update = request + approve a maintenance approval; if
  the approve call fails, the pending request remains until it expires.
- **Hide my email.** Replaces the address with random letters of the same shape. A per-browser preference (`lib/privacy.ts`) until the control plane stores
  it so the CLI and other clients can honor it too.
- **Tunnels.** One server resource; a temporary tunnel is one with a `lease`. The console shows one list (`TunnelList`),
  read page by page from `GET /v1/tunnels` (no `lifetime` = both kinds, with counts). "Make permanent" drops the lease.
- **Install commands.** `/v1/machine-enrollments` returns a token and a POSIX template; the
  console extracts the installer address from `bootstrap_command` (`curl -fsSL <installer> | sh`) and builds both
  shells' commands (`lib/enrollment.ts`): one address for both (it serves `install.sh` to curl and `install.ps1` to
  PowerShell), the token in `PB_TOKEN` and the name in `PB_NAME`, never in a URL. The server should return the per-shell commands itself. Machine names
  are validated against a mirror of `machinealias.Valid`; descriptions are applied with
  `PATCH /v1/machines/{id}` after pairing because the installers cannot carry them.
- **Docs.** Help → Docs is a placeholder until a docs site exists.

## Gaps found while adding history, config, ENV and team controls (2026-11-16)

- **Readiness is machine-only.** `GET /v1/tunnels/{id}/readiness` needs the owner machine's signed proof, so the
  console cannot read it; a temporary tunnel's page shows the lease state instead.
- **Events and logs have no total.** `/events` and `/logs` page forward by cursor (oldest first), so History shows
  Previous/Next and the range, not "of N".
- **Attached state is not in the payload.** A tunnel does not say which teams it is attached to
  (`team_resource_bindings`), so its Team section offers Attach and Detach without a current state.
- **Team grants on tunnels need an attached resource.** `POST /v1/teams/{id}/grants` refuses one that is not
  bound; the grant dialog lists the team workspace's resources.

## Sections waiting on server APIs

The sidebar has these sections; each needs the listed control-plane support.

- **Network** (self-hosted relays and edges). `GET /v1/edges` lists hosted edges for reading.
  Missing: registering, health-checking and removing a self-hosted relay or edge per account,
  and choosing it per machine or workspace.
- **Domains**: see "Domains page" below for the account-level API the console calls.
- **Usage** (detailed bandwidth). `GET /v1/usage` already filters by `machine_id`,
  `resource_kind`, `mode` (direct/relayed), `hosting` (self-hosted/managed) and returns a time
  `series`, which covers per-machine, per-path and over-time views. Missing: a quota/plan cap.
- **Activity**: see "Usage and Activity" below for the read API the console calls.

## Edges and relays

- **Edge selection.** Today each account is served by two edges chosen by the server
  (`GET /v1/edges`). Planned: let users pin edges themselves: one, both, or neither (automatic),
  per account or workspace. The machine page's Network section lists the account's edges with
  place name, hosting (Paperboat or Self-hosted), status and latency.
- **Self-hosted edges** are excluded from `GET /v1/edges` (`edgeplacement` skips
  `selfhost_installations`); the list needs a hosting field so they can appear marked
  "Self-hosted".
- **Latency** from each machine to each edge and relay is measured by the machine and read from
  `GET /v1/machines/{id}/network-latency` (`machineLatencyQuery`). Edge times arrive on the
  machine's runtime attachment (the server keeps only candidates it issued), relay times from its
  signed-in daemon every ~5 min; the server shows measurements under an hour old. The Network
  section shows "—" for an edge and "No relay times from <machine> in the last hour" until the machine
  reports. There are no sample numbers. Relay times come from the user daemon
  (`cli/internal/daemoncmd/relay_latency.go`, needs the user's CLI credential) and only 1 of 8 online
  machines reported any on 2026-11-09, while all 8 reported edges. Needed: find why the others skip
  (the reporter logs "relay latency report skipped" with the stage), and an API listing the account's relays (`GET /v1/edges` lists edges only)
  so Network can name Paperboat's relays without measurements. `scripts/check-network-latency.js` compares the page with the API.

## Machine domains

Machines and services answer on `<name>.<domain>` under every domain in `machine_domains` (`GET /v1/workspaces`). The server
decides the order, and the first is the one to show: the workspace's own, else the default of the server's admin, else
`local_access_base_domain`. `lib/machine-domains.ts` takes the list as it is and gives the addresses down to
`local_access_base_domain`, which always works; the machine's Address menu and the service panel list them. A name with a DNS
record of its own (www) leads elsewhere, so each shown name is asked about once an hour (`GET /v1/private-names/{name}`) and such a
machine is shown under the next domain. The browser never tries a private address itself: that would raise Chrome's prompt for
devices on the local network.

## Bandwidth card

The Machines page's card shows the total Paperboat carried for the workspace's machines in a period (the billing period by
default), up and down, by path and when it flowed, from `GET /v1/usage`. The Usage page opens on the same period
(`?period=`) and adds the tables and the Combined / Managed / Self-hosted menu (`?hosting=`, by the `hosting` of each path; direct traffic uses no relay or edge, so it counts only for Combined). Both use
`useTraffic` and `TrafficChart` (`components/usage/traffic.tsx`). `trafficBreakdown` (`lib/api.ts`) shows what the paths leave
of the total as "Other", so the parts never add up to less without saying so. These are measurements, not a bill.

## Running column

The machines table's Running column says what each machine is running on one muted line,
abbreviated with every kind always shown ("3 term · 0 tun · 1 prev", full words on hover); "—" only when the counts could not be
loaded.

Limitations, all from the missing per-machine count API:

- The console groups three inventories by machine: `GET /v1/terminal-sessions?state=running`
  (`target.machine_id`, account-wide, first 200 only since it pages by offset),
  `GET /v1/tunnels?state=active` (`created_by_host_id`, the creating machine's ID), following cursors up to 10 pages of 200.
  Large accounts can undercount. A counts field on the machine list would replace both.
- A tunnel can have connectors on several machines; it is counted on the machine that created it.
- The three lists refresh every 30 seconds, separately from the machine list (15 seconds).

## Teams (agreed direction, not built)

Product decisions so far, and what the console will show:

- **Creating a team is paying first.** Create team → name → number of seats ($15 per seat per
  month, the owner takes one) → Stripe Checkout → the team exists once payment succeeds.
- **Seats are bought, invites use them.** Billing shows seats used / bought, the next invoice
  date and amount, payment method and invoices (Stripe portal). Inviting with no free seat asks
  "Add a seat: $15/month, prorated, charged now" before sending. A pending invite holds a seat;
  cancelling or expiry frees it. Removing a member frees a seat but does not lower the bill until
  an owner removes seats.
- **One billing date.** The cycle never moves. Seats added mid-cycle are charged at once for the
  days left until the billing date (Stripe proration, `always_invoice`); from the next date the
  bill covers all seats. Seats removed stay paid until the billing date, with no refund.
  Example: 5 seats on 12 May = $75; 3 more on 18 May ≈ 3 × $15 × 25/31 = $36.29 that day;
  12 June = 8 × $15 = $120.
- **Invites are always by email**, including people without an account yet.
- **Roles:** owner (billing, delete, transfer ownership), admin (members, machines, access),
  member (uses what they are granted).
- **Adding a machine** to a team shares a machine its member owns (a machine is always owned by
  the person who adds it; `transfer_to_team` stays an explicit, separate action). Owners and admins
  add directly. Unless the team's policy file says `"approve_new_machines": false`, a member's machine
  waits as a request until an owner or admin accepts it on the team page ("Machines waiting") or
  with `pb team machine approve|decline`; the member sees it waiting, can withdraw it, and sees a
  decline. Activity records the request and the answer. Access still needs separate grants.
- **Team settings are lines of the policy file** (`approve_new_machines`, `allow_private_access`, `record`,
  `recording_view`, `recording_sharing`, `recording_start`, `terminal_sharing`). The team page only renames (the name in its header),
  and leaves or deletes. Saving a policy that records makes the first recording key; the recordings list shows the
  key only when it needs a person (copies to give, a key nobody holds) and has "Replace key" in its "…" menu.
- **Machine access** (team page, owners/admins and a machine's owner): per team machine, "Manage
  access" sets what everyone in the team, or some members, may use: terminal, run commands, SSH/SCP/SFTP,
  files, tunnels and Private network access (`POST /v1/teams/{team}/machine-access`, only what was touched). The list
  and the dialog also show what the policy file's other rules give (`GET /v1/teams/{team}/machine-access`).
- **Default access is shown while enrolling:** "Who can use it: everyone in the team" with what
  they can do (terminal, files, SSH, tunnels), changeable there and later on the
  machine's Access section.
- **Moving machines:** personal → team by the machine's owner (team member; needs approval when a
  member does it); team → personal by an owner/admin, into their own Personal. Moving ends live
  sessions, removes the machine's machine-scoped environment values (they belong to the old
  owner's vault; the confirmation says how many), switches config sync to the new owner's
  default, revokes old access grants, and asks to rename on a name clash. Public tunnels are stopped as part of the move (listed in the confirmation) instead of blocking it.

Backend gaps against this (current behaviour in brackets):

- Team creation tied to checkout [team is created free; checkout is separate on
  `/v1/billing/workspaces/teams/{id}/checkout`].
- Bought seats with free-seat accounting and "add a seat" at invite [Stripe quantity is reconciled
  to the active member count, `ReconcileSeats`]; seat price readable for the UI; proration preview.
- Invites by email, for people without accounts, with a longer expiry [account ID only,
  `InvitationLifetime` 24 h, everyone joins as member].
- Enroll straight into a team [`POST /v1/machine-enrollments` takes only `shell`].
- Machine approval: built (`approve_new_machines`, `machine_requests`, share/approve/decline actions).
- A default grant applied when a machine joins a team, settable at enrollment [grants are
  separate `POST /v1/teams/{id}/machine-grants`; a bound machine without one is unusable].
- Team → personal transfer: server and CLI built (`transfer_to_personal`, back to the enroller, who must still be in the team); the console has no action for it yet (PLAN Log request).
- Moving wipes machine-scoped env values, ends sessions, stops public publications [the move is
  rejected while public tunnels exist; env handling unspecified].
- Members leaving: what happens to machines they shared [unspecified].

## Environment

One list of variables; each value is **set for** one place: the team, all your machines, or one machine. The closest value
wins on a machine (one machine, then all your machines, then the team), in the console, `pb env list` and the CLI's help
alike. Tabs, a route each: **Variables**, **Vaults** (named sets that only machines set up by a recipe get; "vault" means
nothing else) and **Settings** (the environment password, the recovery code, the keys, and who in the active team has
access). A machine's Environment tab, or a machine picked in the header, shows each name once with the value that machine
uses and what it replaces.

- Record ids are hashed and names live inside the encrypted record, so the variables are opened in the browser with the
  environment password (`lib/envvault/`): the CLI's own Go crypto (`cli/cmd/environmentvault-wasm`, built by
  `scripts/build-environment-vault-wasm.sh`) runs in a worker, and keys exist only in its memory (terminating the worker
  is the lock; 10 minutes idle or page leave).
- A saved value is never shown, on purpose (user decision 2026-12-22): the engine has no action that returns one. Copy,
  move and .env import hand it sealed records or the typed text, and get sealed records back.
- The list is one read (`GET /v1/environment/records`) and one engine call for every place; a change is one batch write
  (`records-write`) however many variables it sets. Nothing polls.
- After a change the browser seals a key for each machine that has none for that place yet (the CLI's
  `refreshENVRecordScope`). A machine added later shows "Send them" on its own list.
- A key someone gave the user for a team is taken in when the team's variables are opened, as the CLI does on unlock.
- Browser checks: `scripts/check-env-places.mjs`, `check-environment.js`, `check-named-vaults.mjs`,
  `check-env-vault-recovery.mjs`, `check-env-team-vault.mjs`, `check-env-form-and-rotate-error.mjs`.

## Machine capabilities

Capabilities (terminal, sessions, file transfer, tunnels, environment) are not user-toggleable.
The console shows only what affects use, and does not offer switches to turn them off.
**Keep awake** and **Allow sleep** are the two values of one availability setting
(`desired_mode` is `keep_awake` or `allow_sleep`); the machine page shows it as "Keep awake: On/Off"; those who manage the machine change it from a
caret menu on the value. A muted note follows while `availability.status` is pending ("Waiting for
<machine>"), error or unsupported (no menu). The server reports `offline` while the machine is
offline. Limitation: machines confirm through the privileged host service, so a machine whose
host service never reports stays pending indefinitely, and the console cannot tell that apart
from "not yet"; the server needs to report whether a host service is present.

## Terminals

The terminal is real: `lib/terminal/use-terminal-connection.ts` is paperboat-dashboard's browser
console engine (WTerm + Ghostty, end-to-end encrypted through the WASM worker in
`public/terminal/`) with its protocol handling unchanged. It renders at `/terminals/{id}`
(its own browser tab, outside the console sidebar: the shown terminal's breadcrumb and actions, the strip of tabs, then
the terminal and People panel). "New terminal" on a machine opens `/terminals/new`; the page's "+" adds another terminal
on the same machine, and the arrow beside it (or a right click or long press on "+") one on any machine. Both show the
terminal at once: the renderer, the WASM runtime and the server's start run side by side, keys typed meanwhile are held,
and the connection opens when the start answers, without waiting for `/sharing`. All tabs stay connected. A tab splits
into panes, each its own terminal (`lib/terminal/panes.ts`); tabs, panes and sizes are remembered per account and
workspace in this browser (ids and sizes only). Every pane is a connection, so each counts toward the plan's
browser-terminal limit. `scripts/check-terminal-panes.mjs` checks splits against the stub. The owner's older output
loads after the attach (`lib/terminal/history.ts`) and the bar searches it; `scripts/check-terminal-history.mjs`
checks both. Not yet exercised
against a live machine from this console; that needs a signed-in browser on the console origin.

Server gaps the UI works around:

- **Changing someone's role while they're connected.** Typing is granted by email
  (`interactive_emails`) and participants have no email, so the People panel can only remove
  people. Needed: set viewer/interactive by account id on a live terminal.
- **Who is typing.** No input-attribution event, so the panel cannot show who is typing now.
- **What a terminal shows comes from its machine** (`lib/terminal/details.ts`): title, folder, program and who is attached.
  The list shows its rows at once from the server, asks the server for a signed grant (`terminal-sessions/details`) and
  each machine over the page's encrypted channel (six connections at most), and fills the held places in; every 15 s, or
  60 s with more than six machines on the page. An open terminal is told on its own stream. The server gives the owner
  the names behind the account ids (`people` of `/sharing`); a guest or viewer sees "Owner" and "Participant 9f3a".
- **Guests in the People panel.** While the code is open, code access lists admitted guests, not who is connected;
  `participants[]` does not say whether guests appear there.
- **Reading the join code back.** The code comes back only in the response that creates it, so
  the owner's browser keeps it until it expires (`lib/terminal/invite.ts`); another browser can
  only show it by making a new one, which disconnects guests who used the old one. Needed: an
  owner-only read of the live code, as Meet and Zoom show theirs.
- **Joining with a code** works without an account: `/terminal/{id}` sends people with access to the
  terminal and asks everyone else for the code and a name. The console relay lets exactly
  `code-join` and `guest-browser-ticket` through without a session (the control plane checks the
  origin and the terminal's guest cookie). Guests see account ids only, not names. Invites and the Share link carry `?join=code`, which only picks the first screen
  (code form vs. sign in); the server alone decides access and never says whether codes are on.
- **Signed-in people without access join with a code as guests.** `code-join` ignores the account,
  so they show up under the name they type, not their identity. Linking the guest to the account
  (and showing their email to the owner) needs a server change.
- **Email and code invites are browser-only.** The server marks those terminals `browser_only`
  ("native join, machine and team grants do not follow from it"), so `pb session join` only works
  for team grants and the list hides "Continue in local terminal" for them. Letting invitees join
  from the CLI needs the server's join check and the CLI to accept browser-policy access.
- **`browser-session` reports the raw runtime state** (`running`) where the other endpoints say
  `attached`/`detached`; `terminalCanAttach` accepts both. The server should use one vocabulary.
- **OpenAPI.** `POST /v1/machines/{id}/terminal-sessions` (body `{ name? }`, returns the session)
  and `POST …/browser-ticket` have no schemas; `Machine.permissions` is typed by hand.
- **Runtime build target.** `paperboat-oss/cli/cmd/browserterminal-wasm/build-dashboard-assets.sh`
  still writes to `paperboat-dashboard/public/terminal`; copy into the console's
  `public/terminal` when the WASM changes, or point the script here once the old dashboard retires.

## Tunnels

One server resource (`paperboat.tunnel/v1`), temporary (with a `lease`) or lasting. The console lists,
inspects, changes and stops them (`lib/tunnels.ts`, `components/tunnels/`). Gaps:

- **One New tunnel dialog.** On your own machine it makes a tunnel (with `expires_at` when it is for a while); on a machine
  somebody shares with you, where only the owner's machine could make one, a web app becomes a temporary tunnel.
- **Its Address field**, for a web app, is the subdomain (or the name under your domain) and the tunnel's name in one. The suffix shown is the
  `domain` of `GET …/subdomain-availability`, which also says whether the name is free; the console builds no address itself.
- **Requests** (`components/tunnels/inspector-*`, `lib/inspector/`): captures come from the machine over the encrypted channel and
  stay in the page's memory. The search field's filters and the HAR file are the same as `pb tunnel inspect --filter` and
  `--har`; both sides are held to `cli/cmd/pb/testdata/inspector_shared.json`. A webhook secret is React state only. A tree is drawn
  only for JSON it can show exactly (`bodyView`); anything longer or odder is text, of which only what is in view is drawn.
- **TCP / UDP**: "Both" is one tunnel with `udp_origin` beside its TCP `origin`, on one public port. Its address is
  the region's name and the port, given by the server when it is created, so many tunnels share the host name
  (`default_hostname` of `GET /v1/regions/own`, empty while no domain is ready). On own nodes a tunnel is always at
  `<region>.<own domain>:<port>`; without that domain it is refused (409 `tunnel_domain_required`) with a link to Domains. The Region field shows only when `GET /v1/regions/own` returns
  regions (a hand-picked own pair, at most two). Address is asked only where the workspace has a domain that can stand in front. Anyone with the address can connect: private use needs no tunnel. Where the plan has no public
  ports, the tab shows the machine's private address (`assigned_ip`, and the same x.y as 100.127.x.y on an app machine) instead of a form.
- **"Only me"** covers a private link and a Free workspace's public one, which is closed to everyone else too (`linkAudience`).
  Choosing it always asks for `private`, so the link stays closed after an upgrade. A team's private link without a list
  is not that: "Its owner, and whoever an access rule allows" (`open_to_access_rules`).
- **Temporary tunnels are created from the console**: `POST /v1/tunnels` with a `lease` whose owner is `foreground`
  (a fresh `console_<random>` session ID); the machine finds it in its tunnel list and serves it, and the
  dialog polls `GET /v1/tunnels/{id}` until `lease.state` is `ready`. `local_lease` sessions are only for the CLI's own
  hostd lease; the console must send `foreground`.
- **Lasting tunnels are created from the console** with `POST /v1/machines/{id}/tunnels`: the server checks that the machine is the
  person's own, online and allowed to publish in the workspace, then asks it with a single-use credential; the machine
  makes the tunnel with its own signed `POST /v1/tunnels`, as `pb tunnel create` on it does. A machine of someone else is
  listed as "Not yours".
- **Tunnel address is not editable** once made. The server patches only `name`, `access_mode` and `expires_at`
  (`TunnelPatchRequest`), so the console renames the tunnel only.
- **Folders in an Inbox** open in the list itself: their content is rows of the same table, indented
  (`components/files/folder-rows.ts`), one level per question to the machine, refreshed like the Inbox. Every file and folder
  at any depth has its own id that every call takes, so a nested one is downloaded, shared, sent and deleted like a
  top-level one. A ticked folder stands for all it holds (`lib/inbox-selection.ts`). A folder downloads as a zip.
  A folder goes to an app machine as it does to a computer: uploaded as a tar marked as a directory, with Linux's naming rules.
- **Share a file (drop.new-style) lives on the Files page.**
  Files has "Share a file" next to Send files and "Share link…" in each Inbox row's menu (`components/files/share-dialog.tsx`,
  one dialog for both); the links are temporary tunnels, so Tunnels keeps listing them. The server stays out of the file's
  path: a new file is uploaded into the chosen machine's Inbox over the terminal's encrypted connection
  (`uploadToInbox`, the same as Send files; the machine must host terminals, receive files and serve tunnels), the
  Inbox file is found by the name the machine published, then `POST /v1/machines/{id}/inbox/share`
  (`file_ids`, `access_mode`, `expires_at`; answers a tunnel or an operation) shares it. "Share link…" on an existing Inbox
  file or folder and Share for the selected rows call the same endpoint: one link for up to 100 of them. A folder, or several
  items, open as a page the machine serves, with a zip of everything. One file is served as a temporary tunnel (inline for HTML, Markdown, PDF, images
  and text, `Content-Disposition: attachment` for the rest; the tunnel ends with the link). Where a new file is hosted is
  `Destination` in the share dialog: machines now, "Team storage" later as one more kind.
- **Public hostnames** are the console's name for a route plus, for your own domain, its domain
  binding; adding/removing one does both calls. Removing a domain then a route is two requests,
  so a failure in between leaves the route; the row stays and can be removed again.
- **No stop time.** Ended temporary tunnels show `lease.last_renewed_at` as "Ended". Add `stopped_at`/`ended_at`.
- **`team` access.** The server accepts `access_mode: team` and the CLI has `--team`, but the
  OpenAPI enum is `public | private`, so the console offers only those two.
- **Tunnel states.** `summary_code` values (`ready`, `pending`, `route_unavailable`,
  `custom_domain_required`, `expired`) aren't enumerated in the OpenAPI document.
- **Route and domain endpoints** are registered only when the server has `TunnelResources`
  configured; elsewhere they 404 and the sections show the error.
- **Relay** forwards `If-Match` now (tunnel, route and domain changes need it).
- Not yet exercised against real tunnels; checked with stubbed API data only.

## Files (machine Inboxes)

The Files section lists each online machine's Paperboat Inbox (`lib/files.ts`, `components/files/`).
Privacy: Paperboat never receives an Inbox's file names or contents. The page reads the Inbox from the machine itself over an
end-to-end encrypted channel (`lib/terminal/machine-channel.ts`; the contract is `shared/machinechannel`):

- `POST /v1/machines/{id}/browser-ticket?workspace=` checks access and issues a single-use ticket for the page's key: 404
  `user_machine_not_found` for machines whose Inbox you may not manage (owner, or team owner/admin only), 409 `machine_offline`.
  One connection per machine for the whole page, closed 45 s after its last use.
- `inbox-list` → `{ total, items: [{ id, name, size, received_at }] }`, newest 200; `inbox-delete`; `inbox-send` starts a send to
  another machine and, asked again with the same `send_id`, says how far it is; `inbox-read` gives one range of
  at most 1 MiB. `lib/inbox-download.ts` reads about a second of the line in parallel, writes files of 32 MiB and more to the browser's private storage
  instead of memory, and after a lost connection goes on where it stopped if the file is unchanged.
- Browser checks on a stub answer in the machine's place with `scripts/machine-stub.mjs`.

The server can still ask a machine for one Inbox file's size (the limit of a share link) and ask it to hold one for the app.

**Sending files is one dialog** (`SendFilesDialog`; destinations in `components/files/destinations.tsx`) for the Files page,
files dropped on it, an Inbox file's "Send to…", and an app machine's row and page. Its one list holds every machine, app machines
included; what can't be sent to now is listed with the reason. Tags above the list and the search narrow it (two tags: machines with
both) and "Add all" adds what is left. Each machine is its own send, a few at a time (`lib/send-many.ts`); files are hashed once. To a machine, files go over the terminal's encrypted
browser connection, not the server: `lib/terminal/inbox-upload.ts` opens a shell session per machine only to carry them, uploads
through `FilePasteUploader` and closes the session (it counts toward the plan's browser-terminal limit). An app machine never listens, so a
machine holds its files until the app collects them: the page's machine or the first that can, changeable as "Held on". The app machine
may be closed. The upload ends with `POST /v1/apps/{app_id}/deliveries/{id}/held`, which makes the delivery last as long as
machines keep transfers (7 days) instead of 30 minutes. A file already in an Inbox is held by its own machine
(`POST /v1/machines/{id}/inbox/{file_id}/send`); to another machine that machine sends it itself (`inbox-send` on the machine
channel runs `pb send` there) and the page may close meanwhile. A machine that is signed in as somebody else or not at all answers
`not_signed_in` before anything is sent; then the page pipes the file (`pipedInboxFile` into `uploadToInbox`, a few MiB in memory)
with the viewer's own rights and must stay open. A send that has started never changes its way.
Machines record no sender, so there is no From column.
Team Inbox requests use the existing `GET /v1/team-inbox/requests` and `POST …/{id}/approve|decline`
(`expected_generation`); they carry account IDs only, so a request reads "A teammate wants to send…".
A request holds its file list sealed, with the number of files and their size: the row reads "3 files" at once, then the machine that
receives (or sent) them opens the list and names them over the encrypted channel (`POST /v1/team-inbox/files` signs the question).
A stored request names them only on the receiving machine, and here while ENV is unlocked.

## Access and Recipes (file editors)

`/access` and `/recipes` are text-file editors, not forms (user decision 2026-11-21 removed only the
experimental visual editor; commit 75c21a7d05 removed both pages by mistake and they were restored
2026-12-02). Nothing was removed from the server or CLI side.

- **Access** (Workspace group): Policy file (server validation as you type, Format, Review changes before
  Save), Test, History (Diff/Restore). `config_sync` rules are part of the policy file; there is no separate
  Config sync tab (0c7351ed97). API tokens are the last tab (`/access?tab=tokens`, `/access/tokens/new`): they need no
  right to see the policy. A member who may not see it has two tabs: What you can reach, and API tokens. A token is
Full access only when it has neither `scope` (machine actions) nor `permissions` (areas: none, read, change).
- **Recipes** (Configure group, top-level `/recipes`, not under Settings): list, show, new and edit as a file
  (server error lines with line:column), rotate and revoke with a code, the token shown once; recipes that
  read a vault need ENV unlocked (`lib/recipe-vaults.ts`, `lib/recipe-token.ts`).
- Placement is one place: `lib/sections.ts` (`sections.access`, `sections.recipes`, `navigationGroups`).
- Removed on purpose: the Rules table beside the policy file (`policy-rules.tsx`) and the Form view of the
  recipe editor (`recipe-form.tsx`), with `lib/jsonc-edit.ts` that only they used.

## Config sync

Status (`lib/config-sync.ts`, `components/config/`) is from
`GET /v1/config-sync/status`: per machine the repository, direction (`bidirectional`, `pull_only`,
`push_only`), managed file count, state, and the `conflicts`, `review` and `skipped` paths with
their reasons. By decision, conflicts are only reported; they're resolved on the machine
(`pb config conflict`), and incoming changes are approved there (`pb config approve`). Path
`reason` and `recovery_actions` values aren't enumerated in the OpenAPI document, so the console
shows them humanized (`changed_both_sides` → "Changed both sides").

Start, and a change of repository or direction, is one form (`start-sync.tsx`) and one request
(`POST /v1/machines/{id}/config-assignment/start`): the machine works it out with its own config file, so an offline
machine's form is disabled and says so; nothing is queued. The command stays as the second way, folded below.

Layout: the GitHub block is only the account link; your repositories (any Git URL, GitHub ones pickable once
linked) are their own list in Personal. A team's owners and admins see "Team repositories"
(`/v1/teams/{id}/config-repositories`): GitHub repositories the team reads through its own connection, read only,
and others by their address (`POST .../git`), which each machine reads with its own credentials.

Policy-chosen repositories (FEAT-CONFIGREPOS): `config_sync` rules are edited in the policy file like every other section (Access → Policy file;
its errors read in plain words, and the hint under the file names the section). A machine's
Config sync tab shows `GET /v1/machines/{id}/config-rule` as a Policy rule section. "Chosen by" (machine
detail and the all-machines table) is the status row's `source`: `machine`, `tag_rule`, `recipe`,
`team`. Each repository says "Used by N machines" (`machine_count`). Which machines use a team repository is the
policy's `config_sync`; `allow_other_repository: false` there takes the choice away from the machine's owner.

Policy-started sync: a team policy's `config_sync` rule with `"start": "automatic"` starts config sync automatically on
team-owned machines, which hide "Start syncing", "Repository and direction", and "Stop syncing". On a member's own
machine it waits for the owner's one-time acceptance in the header bell (`GET /v1/config-sync/team-requests`, "Config
sync" tab) or at the top of the machine's Config sync page (`PUT /v1/machines/{id}/config-assignment/team-request`);
Stop syncing stays there and says files stay. Rows with `team_request` or `team_failure` count as needing attention
(amber dot) and are lifted out of the first page of `state=disabled` because the server's `state=configured` filter
excludes disabled rows before attaching them.

## Domains page

Workspace domains (`lib/workspace-domains.ts`, `components/domains/workspace-domains.tsx`; the list, its panel and the DNS
records are in `packages/ui`, which the admin panel uses for the private access domains of the whole server), on `GET/POST /v1/domains`,
`GET/DELETE /v1/domains/{id}` and `POST /v1/domains/{id}/check`. Adding one asks what it is for, tunnels or private access
(`purpose`, at most one private per workspace). Record names are shown relative to the DNS zone they go in, which
`/api/dns-zone` finds by the nearest SOA record. A domain is added once; a tunnels domain's panel
shows the DNS records (the `_acme-challenge` CNAME that proves control, the `*.domain` record that
routes names through the workspace's one `own-<32 hex>.<tunnel base>` target (on Paperboat's edges and on own edges alike, with no A/AAAA records on the customer's domain), an optional apex ALIAS/ANAME
record with a setup/status note, live verification (polled every 5 s while DNS or
the certificate is pending), the one wildcard certificate, and the tunnel hostnames that
use it. Removing is refused while anything uses it. Tunnels ("Add a public hostname") and new
tunnels pick a name under a verified domain (`HostnameInput`); there is no DNS step per hostname.
A private domain has two records (the `_paperboat` CNAME that proves control and `*.domain` to the address every computer
answers itself), no certificate of ours and no users to list. Paperboat's own machine domain (`local_access_base_domain`) is
listed first.

## Network (self-hosted relays and tunnel servers)

`components/network/`: `network-page.tsx` has the tabs Domains (`/network/domains`, which `/network` shows too) and Regions
(`/network/regions`: `regions-section`, `routing-section`); `/network/regions/<region>` is `region-page`. API calls are in
`lib/network.ts`, on `/v1/selfhost/...`. **Users see regions, never Paperboat's nodes.**

- **Regions** have a name and an ID. The ID is typed at creation, never changes and is part of TCP and UDP tunnel
  addresses; the name can be changed. Only a region with no servers that no workspace uses can be removed.
- **Region page:** one Servers list (`server-table`); a row opens the server's Sheet (`server-panel`): address, what it
  runs, ports, version and Update, name and ID, Remove.
- **Add node** (`selfhost/add-dialog`, shared with the admin panel): `POST selfhost/joins` returns the install line once, `GET selfhost/joins/{id}` is
  polled every 3 s until it has a `server_id`; then the same dialog shows what the server runs and its ports.
- **Runs** (`server-runs`): `PATCH selfhost/servers/{id}` with `{tunnels}` or `{relay}`. Turning tunnels off moves them
  first. The console asks before turning a role off (or removing) when nothing else takes over (`useOutage`).
- **Ports** (`server-ports`): the rules come from the server (`shared/edgeports` `ServerPorts`), each open, closed or not
  checked. `firewall` names the server's own firewall when it is the one blocking; otherwise it is the cloud provider's.
  `POST .../port-check` checks again.
- One own region is enough; a backup region is optional, and with two both serve at once, every machine stays connected to
  both, and neither is called primary or backup.
- The two pools: relays `mixed | self-hosted-only | managed-only` (account scope always; PUT sends only `mode`, GET lists every usable own relay in `installation_ids`), edges `managed-only | self-hosted-only`
  (workspace scope). The workspace's pair (`GET/PUT /v1/edges/pair`, Routing) is Paperboat's or your own (`kind`), with `automatic` when no region ids are sent (the server keeps the closest two regions; on own edges every own server stays in the pool so TCP/UDP ports outlive a pair change). Routing shows both Tunnels and Relays in every workspace; a kind with no own nodes shows the global choice with no Change button.
- The server rejects switching tunnel servers while tunnels run (409 `tunnels_running`, `details.items` names them;
  browser terminals always use Paperboat's and never block it). A taken port gets a free number instead of refusing the
  switch. Before confirming a switch between global/Paperboat nodes and own nodes, the dialog calls
  `POST /v1/edges/pair/preview` and lists `new_addresses` (TCP and UDP tunnels that get a new address) and, when
  switching to own nodes, `need_domain` (web tunnels that need your own domain). After switching, `switch-edges` shows
  the PUT answer's `new_addresses` (noting when an address is still empty), what to start again, and the tunnel
  hostnames with their DNS and certificate state (the first ten tunnels': there is no workspace-wide hostname list).

## Services

`components/services/` (`services-view.tsx` is the list on the Machines page's Services tab, `/?tab=services`, and on a machine's Services tab; `service-panel.tsx` what a row
opens; `discovery.tsx` the scan; `publish-dialog.tsx`), `lib/services.ts` on `/v1/services`. The model every text teaches: a published
host has a 127.100.128.x address that works in every app, shown first; `https://<name>.<machine>.<domain>` is the same in the browser;
the LAN address is information and is never offered to copy. The ready commands (`lib/service-commands.ts`) are the CLI's
(`cli/cmd/pb/service_target.go`), and a test compares the two files. `sshName` is the only place that builds an ssh name. "Allow others"
opens `/access?allow=<action>@<target>` with the rule written into the file, unsaved (`lib/policy-rule.ts`). Gaps:

- **A port service has no `address`.** Its machine's 127.100 address is not in `GET /v1/services`, so the workspace list shows only its
  name; the machine's tab and the panel take it from the machine.
- **A subnet's hosts carry no MAC**, so only a host published on its own can be woken.
- **Who else may reach a service** is not in the answer (`reachable_by_you` is about the viewer), so the panel says who published it and
  that rules decide the rest.

## Usage and Activity

**Usage** (`components/usage/usage-page.tsx`) is on the existing `GET /v1/usage`: the included traffic with its relay and
edge split, then under one period (the billing period, 24 hours, 7 or 30 days) and one source menu the total with up/down, the
split by path, the chart (see "Bandwidth card") and a table by machine, or by resource on a machine's tab, with each one's
path mix. It notes when `coverage.native` is false. These are measurements, not billing. `scripts/check-share-and-cards.mjs`
checks this page's controls, the cards and sharing on `pages-stub.mjs`.

**Logs** (`components/logs/`, `lib/logs.ts`) reads `GET /v1/activity` (events carry the server's `area` and
`phrase` from its event catalog; the page carries `retention_days`) and `GET /v1/flows` (network connections;
409 `plan_required` shows the upgrade state and hides Export); the flow row types are the generated `Schemas["Flow"]` and
`["FlowPage"]`. The activity API has no `access_session_id` filter: a connection's "Show activity" narrows to
its member, machine, time and the access events instead.

## Machine details worth reporting in the heartbeat

The machine payload carries capabilities, availability, runtime diagnostics and versions. A
Tailscale-grade machine page would also need, reported by the daemon and stored per machine:

- **Connectivity:** the daemon already measures per-peer latency and connection mode
  (`PeerStatus.LatencyMs` / `ConnectionMode` in `cli/internal/daemonrpc/backend.go`, shown by
  `pb status`); edge and relay connect times are reported (see Edges and relays above), per-peer
  data is not sent to the control plane. Reporting it needs a bounded, privacy-reviewed heartbeat field
  (peer graph and endpoints are sensitive). Also wanted: preferred relay
  region, relay latencies, NAT type, UDP reachability, IPv6, port-mapping support (UPnP, NAT-PMP,
  PCP), and local endpoints.
- **System:** OS name and version (kernel, macOS or Windows build), hostname, uptime, CPU and
  memory, disk free for file transfers.
- **Client:** release channel, auto-update on/off, last update result, daemon start time.
- **Security:** identity key expiry or rotation date, SSH host key fingerprints (already served
  by `/v1/machines/{id}/ssh-host-keys`).

## Product analytics (PostHog)

`lib/analytics.ts`: explicit events, no SDK, no autocapture, no session replay, no cookies. The project's
host and public key are what an admin set on the server (`usage_statistics` of `/v1/client-configuration`).
Without them, with Do Not Track or Global Privacy Control, or with Settings → Privacy → "Share usage
statistics" off (per browser), nothing is sent; a blocked request is ignored. The marketing site, the console and the
server send to the same PostHog project; every event carries `app` = `site`, `console` or `server` to split them.
Events carry the account's server id and coarse properties only: never email, machine or team name, command, file
name, query string or content. Nothing runs in apps behind tunnels.

Every console event also carries `$session_id` (random per tab, sessionStorage), `$pathname` / `$current_url` (the
route template, e.g. `/machines/[machineId]`, never an id, a name or a query), `$host`, and `$browser`, `$os`,
`$device_type` (derived from the user agent here, the SDK-less API does not do it). PostHog derives the country from
the request address and the project setting "Discard client IP data" drops the address (set under Settings → Project →
IP data capture configuration; the console no longer sends `$geoip_disable`).

| Event | App | When | Properties |
|---|---|---|---|
| `$pageview`, `$pageleave` | console, site | a page is shown / left (PostHog's own names, so Web Analytics works) | `$referring_domain`; site adds `utm_*` |
| `install_command_copied`, `signup_clicked` | site | the install command is copied / a link to the console is clicked | `platform` / `label`, `path` |
| `add_machine_started` | console | Add machine dialog got its pairing token | `workspace_kind` |
| `machine_paired` | console | the server reports the enrollment `ready` with a machine | `workspace_kind`, `via` |
| `cli_approved` | console | the server accepted the approval on `/cli/authorize` | `enroll` |
| `tunnel_created` | console | the server answered a tunnel created from the console | `workspace_kind`, `access`, `temporary`, `own_address` |
| `invitation_accepted` | console | the server accepted a team invitation | `role` |
| `checkout_completed` | console | billing shows the plan after the page waited for Stripe's webhook | `workspace_kind`, `product` |
| `signed_up` | server | an account was created (the first sign-in of a new person, in `auth.VerifyCallback`) | |
| `signed_in` | server | an account signed in | |
| `plan_changed` | server | a workspace's plan or state changed: a Stripe reconcile (`plan.changed` audit row) or an operator grant/revoke | `plan`, `state` |
| `machine_enrolled` | server | a machine was created by `pb pair`/recipe (`via` = cli) or approved in the console (`via` = console) | `via` |
| `team_created` | server | a team was created | |
| `feature_used` | server | first use of a feature by an account, at most once a day: terminal, exec, transfer, ssh (native usage reports), tunnel, env (vault created), recipe | `feature` |

The server sends `signed_in`, `machine_enrolled`, `team_created`, `plan_changed` and the tunnel/env/recipe `feature_used` events by
reading its audit log (`server/internal/posthogcapture`, one worker, replay-safe by event id) and the terminal, exec,
transfer and ssh ones when a host reports usage; the same setting turns it on. The admin
Analytics page (Website / Console) reads these through `server/internal/posthogquery`.

Without PostHog the page has the server's own numbers (`server/internal/productusage`): one row per person, UTC day and
feature, from the same audit log and usage reports. For them the console says `POST /v1/me/activity` with an event, at
most once a minute and under the same switches; it holds no page and nothing else. The server ignores it
while the page reads PostHog. This is why the Settings switch is there on every server.

Verified end to end on 2026-11-16: `scripts/check-analytics.mjs` pairs a machine through the Add machine dialog and creates a
tunnel through the New tunnel dialog on the live console, and records that the browser sent `add_machine_started`,
`machine_paired` and `tunnel_created` and that the analytics host answered each with HTTP 200
(`private smoke receipt console-analytics-20261116.txt`). The check cannot read PostHog's own event list (no personal
API key is kept here), so "arrived" means accepted by its capture endpoint.

Tunnels are created by `pb tunnel`, not the console, so there is no console tunnel event.
The marketing site's events are in the table above (see its `.env.example` for the build settings).
