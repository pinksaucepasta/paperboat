// G-19 console sweep: the pages every account can open and what an idle page may request. Pure data and judgement, no
// browser: g19_pages.mjs drives it, test_g19_sweep.py checks ROUTES against console/lib/sections.ts and console/app and
// POLLS against the console source (refetchInterval), so a new page or a new poll fails the selftests until it is added here.
import { judgePolling, shape } from "./polling.mjs"

export const IDLE_SECONDS = 30
// a page's own start: the load itself may fetch one endpoint a few times (several components, a retry), never more
export const LOAD_FETCHES = 3

// Pages of the restored Access and Recipes sections (sections.ts). The selftest holds them to console/app and sections.ts
// only once they are there, so the sweep stays valid on a console tree from before the restore and after it.
export const RESTORED = ["/access", "/recipes"]

const tab = (...names) => names.map((name) => `/machines/<machine>${name ? "/" + name : ""}`)
const machineTabs = tab(
  "",
  "terminals",
  "tunnels",
  "services",
  "files",
  "environment",
  "config",
  "usage",
  "logs",
)

// <machine> becomes the paired machine's id. Mirrors console/lib/sections.ts (sections, networkTabs, environmentTabs, machineTabs)
// plus the settings and account pages of console/app.
export const ROUTES = [
  "/",
  "/terminals",
  "/files",
  "/tunnels",
  "/environment",
  "/environment/vaults",
  "/environment/settings",
  "/config",
  "/network",
  "/network/domains",
  "/network/regions",
  "/usage",
  "/logs",
  "/access?tab=tokens",
  "/access?tab=agents",
  "/team",
  "/billing",
  ...RESTORED,
  "/access/tokens/new",
  "/account",
  "/account/delete",
  ...machineTabs,
]

// Pages that send a sign-in older than five minutes to sign-in on purpose (delete-account.tsx, server accountdeletion
// ReauthenticationWindow): the sweep opens them late, so reaching the hosted sign-in counts as loaded. account_delete.mjs checks the page itself.
export const REAUTH = ["/account/delete"]

// console/app pages that are not swept, each with why
export const NOT_SWEPT = {
  "/machines/[machineId]/[tab]": "its tabs are listed above",
  "/environment/vaults/[name]": "needs a vault",
  "/network/regions/[region]": "needs a region of the account's own",
  "/tunnels/[id]": "needs a tunnel",
  "/tunnels/[id]/inspect": "needs a tunnel",
  "/recordings/[id]": "needs a recording",
  "/r/[id]": "needs a recording shared by link",
  "/auth/switch": "signs the account out",
  "/agents/authorize": "needs a sign-in request an agent is waiting on",
  "/link": "needs a one-time sign-in link",
  "/login": "the sign-in page; the sweep is signed in",
  "/login/provider/[providerId]": "needs a sign-in provider of a self-hosted server",
  "/login/failed":
    "only a self-hosted server that cannot start a sign-in leads here (console/lib/outage-report.test.ts)",
  "/login/team": "finds the team of a work address, for somebody signed out (check-company-sign-in)",
  "/login/team/[team]": "needs a team with a company sign-in (check-company-sign-in)",
  "/setup": "the page of a team's setup link, for somebody without an account (check-company-sign-in)",
  "/login/team/[team]/callback": "the way back from a team's company (check-company-sign-in)",
  "/team/sign-in": "sets up a team's company sign-in (check-company-sign-in)",
  "/auth/maintenance":
    "only during maintenance (console/scripts tests cover it); without one it goes on to the sign-in",
  "/terminal/[id]": "a live terminal session (G-10, G-23)",
  "/terminals/[id]": "a live terminal session (G-10, G-23)",
  "/terminals/new": "starts a terminal session (G-10, G-23)",
  "/recipes/new": "creates a recipe (a first session has none)",
  "/recipes/[name]": "needs a recipe",
  "/recipes/[name]/edit": "needs a recipe",
  "/access-login": "sign-in of a tunnel's visitor (G-18)",
  "/auth/deleted": "sign-in outcome page (G-01, G-22)",
  "/auth/failed": "sign-in outcome page (G-01, G-22)",
  "/auth/sign-out-failed": "only a sign-out that could not end the session leads here (console/lib/outage-report.test.ts)",
  "/cli/authorize": "needs a CLI approval code (G-03)",
  "/github/callback": "GitHub redirect target (G-34)",
  "/github/connect": "starts the GitHub connection (G-34)",
}

// What the console polls (console/lib/*.ts, console/components/**): path of the request with ids as :id, every = seconds
// between two requests in the poll's fastest state (a poll that speeds up while something settles is given its fast rate),
// source = the file with the refetchInterval, pages = the routes that mount it ("all": every console page; [] = only a
// dialog or a state a first session does not reach), n = queries of that path with their own interval.
const poll = (path, every, source, pages = [], n = 1) => ({ path: `/api/v1/${path}`, every, source, pages, n })
const pickers = ["/terminals", "/tunnels", "/files", "/environment", "/config", "/usage", "/logs"] // machine picker
export const POLLS = [
  poll("team-inbox/requests", 60, "lib/requests.ts", "all"),
  poll("team-invitations", 60, "lib/requests.ts", "all"),
  poll("teams/:id", 60, "lib/requests.ts", "all"),
  // Presence: 3 s only while it matters and the server does not tell of changes (HELD); 10 s later, 60 s while it does.
  poll("machines", 3, "lib/presence.ts", [
    ...pickers,
    "/access/tokens/new",
    "/tunnels/[id]/inspect",
    "/tunnels/[id]",
    "/terminals/[id]",
    "/terminal/[id]",
  ]),
  poll("machines", 3, "lib/presence.ts", ["/"]),
  poll("machines/summary", 60, "lib/api.ts", ["/"]),
  poll("machines/running-counts", 30, "lib/api.ts", ["/"]),
  poll("machines/:id", 3, "lib/presence.ts", [
    ...machineTabs,
    "/files",
    "/tunnels/[id]/inspect",
    "/tunnels/[id]",
    "/terminals/[id]",
  ]),
  poll("machines/:id/network-latency", 120, "lib/api.ts", ["/machines/<machine>"]),
  poll("tunnels", 15, "lib/tunnels.ts", ["/tunnels", "/machines/<machine>/tunnels"]),
  poll("tunnels/:id", 3, "lib/tunnels.ts", ["/tunnels/[id]", "/tunnels/[id]/inspect"]),
  poll("tunnels/:id/status", 10, "lib/tunnels.ts", ["/tunnels/[id]"], 2),
  poll("tunnels/:id/domains", 15, "lib/tunnels.ts", ["/tunnels/[id]"]),
  poll("tunnels/:id", 1, "components/tunnels/new-tunnel.tsx", []), // the create dialog, until it is connected
  poll("tunnels/:id", 1, "components/tunnels/starting.tsx", []), // the create dialog of a temporary tunnel, until routing
  poll("tunnels/:id", 1, "components/tunnels/new-tunnel.tsx", []), // the same for a tunnel
  poll("tunnels/:id/status", 2, "components/tunnels/trust-certificate.tsx", []), // the create dialog of a device over HTTPS
  poll("selfhost/installations", 10, "lib/network.ts", ["/network/regions"]), // pool servers, once there is a region
  poll("selfhost/servers", 3, "lib/network.ts", ["/network/regions/[region]"]),
  poll("selfhost/joins", 3, "lib/network.ts", []),
  poll("selfhost/regions", 10, "lib/network.ts", ["/network/regions", "/network/regions/[region]"]),
  poll("edges/pair", 30, "lib/network.ts", ["/network/regions"]),
  poll("domains", 5, "lib/workspace-domains.ts", ["/network/domains", "/tunnels/[id]"]), // 60 s unless one is settling
  poll("config-sync/status", 15, "lib/config-sync.ts", ["/config", "/machines/<machine>/config"], 2), // machines that sync + conflicts
  poll("config-sync/status", 60, "components/config/config-sync.tsx", ["/config"]), // machines that don't sync
  poll("services", 2, "lib/services.ts", ["/", "/machines/<machine>/services"]), // 15 s idle, 2 s while checking/waking
  poll("services/:id/hosts", 2, "lib/services.ts", []),
  poll("machines/:id/discovered", 2, "lib/services.ts", []), // only while a scan runs
  poll("machines/:id/inbox", 30, "lib/files.ts", ["/files", "/machines/<machine>/files"]),
  poll("team-inbox/requests", 30, "lib/files.ts", ["/files", "/machines/<machine>/files"]),
  poll("terminal-sessions", 15, "lib/terminal/queries.ts", ["/terminals", "/machines/<machine>/terminals"], 3), // page + open and closed counts
  poll("terminal-sessions/details", 15, "lib/terminal/details.ts", ["/terminals", "/machines/<machine>/terminals"]), // while one is open
  poll("terminal-sessions/:id/sharing", 60, "lib/terminal/queries.ts", ["/terminals/[id]"]),
  poll("terminal-sessions/:id/browser-session", 60, "components/terminal/terminal-join.tsx", ["/terminal/[id]"]),
  poll("machine-enrollments/:id", 2, "lib/enrollment.ts", []), // the Add machine dialog
  poll("mcp-clients", 3, "components/access/agent-connect.tsx", []), // the dialog that connects an agent, until it is there
  poll("billing/workspaces/personal", 2, "components/billing/billing-page.tsx", []), // /billing?checkout=done, 60 s
  poll("workspaces", 2, "components/team/team-page.tsx", []), // /team?created=, 60 s
  poll("auth/teams/:id", 3, "lib/team-sign-in.ts", []), // /login/team/<team>, while the team adds the person
  poll("activity", 15, "lib/logs.ts", ["/logs", "/machines/<machine>/logs"]),
  poll("flows", 15, "lib/logs.ts", ["/logs", "/machines/<machine>/logs"]),
  poll("teams/:id/audit-streams", 15, "lib/audit-streams.ts", ["/logs"]),
  poll("teams/:id/recordings", 3, "lib/recordings.ts", [
    "/terminals",
    "/machines/<machine>/terminals",
  ]), // 15 s idle, 3 s while recording
  poll("announcements", 300, "lib/announcements.ts", "all"),
  poll("inspector/credentials/:id/renew", 15, "lib/inspector/channel.ts", ["/tunnels/[id]/inspect"]),
]
// timers that make no HTTP request; request-files.tsx asks the sender's machine over the page's encrypted channel
export const NOT_HTTP = ["lib/inspector/feed.ts", "components/files/request-files.tsx", "lib/envvault/crypto.ts"]
// Requests the server holds until something changes (lib/presence-live.ts), at most `seconds`: one after the other, not a poll.
export const HELD = { "/api/v1/machines/events": 25 }

const keyOf = shape

/** counted: [[path, times]] of /api/ requests one page made; route: its ROUTES entry (ids as <machine>); seconds: how long it was watched. -> problems. */
export function judgeIdle(counted, route, seconds) {
  const problems = judgePolling(counted, 0, seconds) // no shared poll faster than every 3 s, whatever the table says
  const here = POLLS.filter((poll) => poll.pages === "all" || poll.pages.includes(route))
  const merged = new Map()
  for (const [path, count] of counted) merged.set(keyOf(path), (merged.get(keyOf(path)) ?? 0) + count)
  for (const [key, count] of merged) {
    const polls = here.filter((entry) => entry.path === key)
    const held = HELD[key] ? Math.ceil(seconds / HELD[key]) : 0
    const allowed =
      LOAD_FETCHES + held + polls.reduce((sum, entry) => sum + entry.n * Math.floor(seconds / entry.every), 0)
    if (count > allowed)
      problems.push(
        `${key} was requested ${count} times in ${Math.round(seconds)}s, at most ${allowed} (${polls.length ? `polled every ${polls.map((entry) => entry.every).join("s and every ")}s` : "not a poll"}) on ${route}`,
      )
  }
  return problems
}
