# Console notes

What is not obvious from the code: how the console and the server share work, and what the server does not say.

## Answers of the server

- `lib/api-schema.d.ts` (types) and `lib/api-responses.generated.json` (the shape of each answer) are generated from
  `server/docs/openapi.json` with `bun run api:types` and `bun run api:responses`. `bun run api:check` fails when one is stale.
- `api()` and the other readers call `checked()` (`lib/api-validate.ts`). Unknown fields are ignored; a wrong type or a missing
  required field fails as `invalid_response` with the operation and the field. Enums and limits are not checked. A new required
  field therefore needs the server first, and a value in every stub of `scripts/`.
- An endpoint a server does not have answers 404 `not_on_this_server`. What it has is in `features` of
  `GET /v1/client-configuration`; offer an optional thing only when its name is there.
- No domain is written in the code. Domains come from `GET /v1/client-configuration` and `GET /v1/workspaces`.
- `shared` on a machine means "bound to a team", not "shared with you". Whose it is comes from `owner_account` and
  `owner_team_id` (`machineOwner` in `lib/api.ts`).
- Events and logs of a tunnel have no total: they page by cursor, so there is no "of N".

## Machines

- **Names.** A machine answers under every domain in `machine_domains` of its workspace; the server decides the order and the
  first is shown (`lib/machine-domains.ts`). `local_access_base_domain` always works. The browser never tries a private address
  itself: that raises the browser's prompt for devices on the local network.
- **Keep awake** is one setting with two values. The machine's service confirms a change; when it is online and has not after two
  minutes on the page, the console says so. The server has no time of the change, so a reload starts the two minutes again.
- **Relay times** come from the signed-in pb on the machine, edge times from its connection. A machine without that sign-in has
  no relay times.
- **Moves.** Only the owner changes: personal to team, team to personal. A team's machine holds only values saved in that
  team's workspace, a person's own ones there included. Personal values stay behind and come back with the machine.

## ENV

- Variables open in the browser with the environment password. The crypto is pb's own Go code in a worker
  (`lib/envvault/`, built by `scripts/build-environment-vault-wasm.sh`); keys are only in its memory, and ending the worker is the lock.
- A saved value is never shown, on purpose: the engine has no action that returns one. Copy, move and import hand over sealed
  records.
- The closest value wins: one machine, then all your machines, then the team. "Vault" means only a named set for recipes.
- While the variables are unlocked in a visible tab, the browser seals a key for each machine that lacks one: after a change,
  and by itself for a machine added later (`lib/envvault/deliver.ts`, at most one round a minute). When that fails, the
  machine's list says why and offers "Send them".

## Terminals

- `lib/terminal/use-terminal-connection.ts` connects end to end through the worker in `public/terminal/`, built by
  `scripts/build-terminal-wasm.sh`. Every pane is a connection and counts toward the plan's limit of browser terminals.
- Title, folder, program and who is attached come from the machine over the encrypted channel (`lib/terminal/details.ts`), never
  from the server. The list shows its rows first and fills these in.
- **The join code is kept only by the browser that made it** (`lib/terminal/invite.ts`). The server stores a keyed hash and never
  gives the code back, on purpose. Another browser can only make a new one, which ends the old one and its guests.
- A terminal shared by email or code is reached only through the edge; `pb session join` opens it with the same tickets as this page.
- `code-join` and `guest-browser-ticket` are the only terminal calls that pass without a session. Guests join under the name
  they type, or under their account's name, marked "Signed in", when they are signed in. They stay guests, and the owner is
  not told their email.
- The People panel removes people and changes what they may do. Everybody in the terminal sees names; emails and account ids
  go to the owner only.

## Files

- The server never has an Inbox's file names or contents. The page reads the Inbox from the machine over an encrypted channel
  (`lib/terminal/machine-channel.ts`; the contract is `shared/machinechannel`), one connection per machine for the whole page.
- Large downloads go to the browser's private storage and continue after a lost connection (`lib/inbox-download.ts`).
- Sending is one dialog for every place. To a computer, files go over the terminal's encrypted connection, which counts toward the
  limit of browser terminals meanwhile. A phone does not listen: a machine holds its files until the app collects them.
- A file in an Inbox is sent by its own machine and the page may close. When that machine is not signed in as the viewer, the
  page passes the file on and has to stay open.
- A request names its sender (`sender_name`) only while both are in the team. A machine writes down who sent what arrives, by the
  server's signature, beside the files in its Inbox; a file put there, renamed or changed by hand names nobody.
- A request's file list is sealed. The row shows the number of files at once, and the names when the receiving machine opened it.

## Tunnels

- There is one server resource. A temporary tunnel is one with a `lease`; "Make permanent" drops it. An ended one has
  `lease.ended_at`.
- Lasting tunnels are made by the machine itself, asked through `POST /v1/machines/{id}/tunnels`. Temporary ones are made with
  `POST /v1/tunnels` and a lease whose owner is `foreground`; `local_lease` is only for pb.
- A public hostname is a route and, for an own domain, its binding. Deleting the route with `remove_domain=true` takes both; a
  name another route still has stays. Adding one is two requests, and the console takes the route back when the second fails.
- "Both" for TCP and UDP is one tunnel on one public port with a route for each.
- "Only me" always asks for `private`, so the link stays closed after an upgrade.
- `GET /v1/tunnels/{id}/readiness` needs the machine's signed proof: the console cannot read it.
- What the Requests tab shows comes from the machine and stays in the page's memory. Its filters and the HAR file are the same as
  pb's; both are held to `cli/cmd/pb/testdata/inspector_shared.json`.

## Domains and regions

- A tunnels domain is added once and proved with its DNS records; a hostname under it needs no DNS step. `used_by` of
  `GET /v1/domains` names every tunnel that has a hostname there, and is where the check after a region change starts.
- Record names are shown relative to their zone, which `/api/dns-zone` finds by the nearest SOA record.
- Users see regions, never Paperboat's nodes. A region's ID never changes and is part of the address of TCP and UDP tunnels.
- Changing between Paperboat's regions and own ones is refused while tunnels run (409 `tunnels_running` names them).
  `POST /v1/edges/pair/preview` tells before it what gets a new address and what needs an own domain.

## Services

- A published host has its own `address`, which works in every app. A port is at its machine's address, which the service list
  does not carry: the console reads the workspace's machines for it. The LAN address is information and is never offered to copy.
- The commands (`lib/service-commands.ts`) are the same as pb's (`cli/cmd/pb/service_target.go`); a test compares the two.
- `reachable_by_you` is about the viewer. Who else may reach a service is not in the answer.
- "Allow others" opens the policy file with the rule written in and unsaved (`lib/policy-rule.ts`).

## Access, recipes and config sync

- The policy file and recipes are edited as text files, on purpose: no forms and no table of rules beside them.
- API tokens need no right to see the policy, so a member without it still has that tab.
- Conflicts of config sync are only reported; they are resolved on the machine (`pb config conflict`, `pb config approve`).
- Starting or changing config sync is worked out by the machine with its own files, so it needs the machine online.
- A team's rule starts by itself on the team's machines and waits for the owner's acceptance on a member's own.

## Usage and statistics

- The numbers of `GET /v1/usage` are measurements, not a bill. What the paths leave of the total is shown as "Other".
- `lib/analytics.ts` sends a fixed list of events, with coarse properties and route templates only: never an email, a name, a
  command, a query or content. With Do Not Track, Global Privacy Control or the switch in Settings off, nothing is sent.

## Browser checks

- `scripts/check-*` run against the development console with stubbed answers (`pages-stub.mjs`); `machine-stub.mjs` answers
  in a machine's place. Each says at its top how to run it.
