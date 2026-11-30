# limits

`limits.go` holds every server-enforced **product limit** per plan (free, pro, team). Check sites
read `limits.ForPlan(plan)` or `limits.Teams()`; the billing overview
(`GET /v1/billing/workspaces/...`, `limits`) reports them to the cli and console. Tests change a
value with `limits.SetForTest`.

Free and pro have no teams: team members, invitations and seats are 0 there and the overview of a
personal workspace omits them. A team workspace is always on the team plan.

`config.PlanLimits` (machines, publications, browser terminals, viewers, public TCP, SDK, fair use)
remains the self-hosted override layer; its defaults come from here.

## Product limits still owned elsewhere (phase B)

These are product limits enforced on clients or kept in config; they move here or get delivered
from the server in a follow-up:

| limit | value | file |
|---|---|---|
| per-machine terminals / attachments / preview targets | 256 / 128 / 20 | cli/internal/hostruntime/config/config.go:47 |
| ENV value size, managers, hosts | 32767 B / 32 / 512 | cli/internal/environmente2ee/types.go:20-24 |
| recipe caps | 16 previews/tunnels/vaults, 32 tags, 64 reach | shared/recipe/recipe.go:22-36 |
| tunnel route caps | see file | shared/tunnelrouterules/rules.go:30-36, cli/cmd/pb/tunnel_route.go:101-110 |
| edge free-tier pacing | 10/50 req/s, 24/32 MiB/s | shared/edgelimits/edgelimits.go |
| recordings retention / quota | 30 d / 2048 MiB | server/internal/config/recordings.go:22 |
| session and retention windows | 30 d login, 12 h / 30 min resource | server/internal/config/browser_sessions.go:17, retention.go:83-86 |
| user-facing rate limits | sign-in 30/min etc. | server/internal/config/config.go:669 |
| list paging | 50 / 200 / 10000 | cli/cmd/pb/list_paging.go:16-21 |
| name lengths, public TCP port range | 63 / 64; 10000-59999 | shared/machinename/machinename.go:15, shared/edgeports/ports.go:16 |
| preview lease | 24 h | server/internal/previewv1/service.go:42 |
| announcements | 20 shown, title 80 / body 280 | server/internal/announcements/user.go:13, announcements.go:40-41 |
| API tokens per member | 100 | server/internal/config/config.go:670 (config) |

## Safety bounds (not product limits; stay at their sites)

| bound | value | file |
|---|---|---|
| relay MaxAllocations / MaxAccountAllocations | 128 / 16 | relay/peerrelay/server.go:24-28 |
| teams operation receipts / receipt bytes / invitation history | 4096 / 1024 / 4096 | server/internal/teams/types.go:100-103 |
| derpquic MaxControl / MaxPacket | 128 KiB / 2048 B | relay/derpquic/wire.go:21-22 |
| relay grant timing | 12 h lifetime, 5 min handover | shared/relaylimits/relaylimits.go:13-32 |
| region carriers | 8 (4 serving) | shared/runtimeattachment/protocol.go:37-38 |
| connector carrier / snapshot bounds | see file | shared/connectorprotocol/carrier_limits.go:19-24, config_snapshot_material.go:30 |
| terminal snapshot sessions | 32 | shared/terminalprotocol/protocol.go:11 |
| HTTP header / body | 64 KiB / 1 MiB | server/internal/config/config.go:662 |
| rate-limit tables (MaxClients 100000, BrowserBeginMaxLive 20000) | | server/internal/config/config.go:669 |
| env vault scope / grant bytes | 256 KiB+2048 / 4096 | server/internal/environment/vault_scopes_protocol.go:27-28 |
| vault record size / batch | 34943 B / 128 | server/internal/environment/vault_records_protocol.go:10-11 |
| operator ban IP blocks / grant amount | 20 / 1<<50 | server/internal/operatoractions/ipblock.go:15, planlimits/entitlements.go:47 |
| preview lease renewals per batch | 100 | server/internal/httpapi/preview_lease_renewals.go:17 |
| machine service candidates | 4 x MachinesPerService | server/internal/machineservices/service.go |
| edge addrlimit | 256 streams/address, 16384 keys | shared/addrlimit/addrlimit.go:26 |
| edge usage counters | 16384 | edge (MaxCounters) |
| TLS takeover holds | 256 / 16 | edge/internal/edgehttp/shared_tls_listener.go:107 |
| SCIM directory | 10000 users | server/internal/teamidentity/workos.go:85 |
| storedfiles parts / recipients / metadata | 65536 / 128 / 16 MB | shared/storedfiles/storedfiles.go:12-14 |
| cli localapi watch events | 1024 | cli/internal/localapi/server_unix.go:146-149 |
| console terminal output / record limits | 512 KiB / 8192 | console/public/terminal/output-flow.js:3-7 |
