# limits

`limits.go` holds every server-enforced **product limit** per plan (free, pro, team). Check sites
read `limits.ForPlan(plan)` or `limits.Teams()`; the billing overview
(`GET /v1/billing/workspaces/...`, `limits`) reports them to the cli and console. Tests change a
value with `limits.SetForTest`.

Free and pro have no teams: team members, invitations and seats are 0 there and the overview of a
personal workspace omits them. A team workspace is always on the team plan.

A `PlanSet` (traffic, machines, tunnels, TCP and UDP tunnels, browser terminals, viewers of a shared terminal, relay speed and the
speed once the traffic is used up) only starts here: a server that sells plans keeps them in the database (`billing_plan_limits`,
`server/ee/billing/plans.go`), an admin changes them in the admin panel, and every process reads them again within half a minute.

## Client-enforced caps (phase B, done)

`Client()` holds the caps clients enforce locally and the server sends them at `GET /v1/client-caps`
(`shared/clientcaps`): per-machine terminals / attachments / temporary tunnel targets (256 / 128 / 20), recipe
caps (32 tags, 64 reach, 16 vaults / tunnels), tunnel route rules (8 header rules, 4
redirects) and list paging (50 / 200 / 10000). The cli caches the answer for an hour and refreshes it in
the background; `clientcaps.Merge` keeps the built-in value for any cap an older server leaves out or
sends above it (a server can lower a cap, never raise it). Edge free-tier pacing is `EdgeIngress()`,
sent to every edge in the heartbeat answer (config.EdgeIngressLimits overrides it when self-hosted).

## Product limits still owned elsewhere

These are product limits enforced on clients or kept in config; they move here or get delivered
from the server in a follow-up:

| limit | value | file |
|---|---|---|
| ENV value size, managers, hosts | 32767 B / 32 / 512 | cli/internal/environmente2ee/types.go:20-24 |
| tunnel route byte/length bounds, flag ranges | see file | shared/tunnelrouterules/rules.go:30-36, cli/cmd/pb/tunnel_route.go:101-110 |
| recordings retention / quota | 30 d / 2048 MiB | server/internal/config/recordings.go:22 |
| session and retention windows | 30 d login, 12 h / 30 min resource | server/internal/config/browser_sessions.go:17, retention.go:83-86 |
| user-facing rate limits | sign-in 30/min etc. | server/internal/config/config.go:669 |
| name lengths, public TCP port range | 63 / 64; 10000-59999 | shared/machinename/machinename.go:15, shared/edgeports/ports.go:16 |
| `pb tunnel <port> --ttl` | 24 h | cli/cmd/pb/temporary_support.go:111 |
| announcements | 20 shown, title 80 / body 280 | server/internal/announcements/user.go:13, announcements.go:40-41 |
| API tokens per member | 100 | server/internal/config/config.go:670 (config) |

## Safety bounds (not product limits; stay at their sites)

| bound | value | file |
|---|---|---|
| teams operation receipts / receipt bytes / invitation history | 4096 / 1024 / 4096 | server/internal/teams/types.go:100-103 |
| derpquic MaxControl / MaxPacket | 128 KiB / 2048 B | relay/derpquic/wire.go:21-22 |
| relay grant timing | 12 h lifetime, 5 min handover | shared/relaylimits/relaylimits.go:13-32 |
| region carriers | 8 (4 serving) | shared/runtimeattachment/protocol.go:37-38 |
| connector carrier / snapshot bounds | see file | shared/connectorprotocol/carrier_limits.go:19-24, config_snapshot_material.go:30 |
| terminal snapshot sessions | 32 | shared/terminalprotocol/protocol.go:11 |
| HTTP header / body | 64 KiB / 1 MiB | server/internal/config/config.go:662 |
| rate-limit tables (MaxClients 100000, BrowserBeginMaxLive 20000) | | server/internal/config/config.go:669 |
| env vault scope (names and values of one place) / grant bytes | 256 KiB / 4816 | server/internal/environment/vault_scopes_protocol.go:29-30, shared/vaultprotocol/limits.go |
| vault record size | 34943 B | server/internal/environment/vault_records_protocol.go:10-11 |
| operator ban IP blocks / grant amount | 20 / 1<<50 | server/internal/operatoractions/ipblock.go:15, planlimits/entitlements.go:47 |
| temporary tunnel lease renewals per batch | 100 | server/internal/httpapi/tunnel_lease_renewals.go |
| machine service candidates | 4 x MachinesPerService | server/internal/machineservices/service.go |
| edge addrlimit | 256 streams/address, 16384 keys | shared/addrlimit/addrlimit.go:26 |
| edge usage counters | 16384 | edge (MaxCounters) |
| TLS takeover holds | 256 / 16 | edge/internal/edgehttp/shared_tls_listener.go:107 |
| SCIM directory | 10000 users | server/internal/teamidentity/workos.go:85 |
| storedfiles parts / recipients / metadata | 65536 / 128 / 16 MB | shared/storedfiles/storedfiles.go:12-14 |
| cli localapi watch events | 1024 | cli/internal/localapi/server_unix.go:146-149 |
| console terminal output / record limits | 512 KiB / 8192 | console/public/terminal/output-flow.js:3-7 |
