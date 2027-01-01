import type { Evidence, UnitState } from "./decide.ts"
import type { UptimeDay } from "./uptime.ts"
export type { UptimeDay }

export interface Env {
  DB: D1Database
  /** static assets of the page (absent in the local staging/demo Workers) */
  ASSETS?: Fetcher
  /** secret: JSON {"<vantage>": "<hex key>"} for the probe hosts that may write results */
  PROBE_KEYS: string
  /** secret: bearer token of the admin panel */
  ADMIN_TOKEN: string
  /** var: JSON [{unit, url, expect?, redirect?}] the Worker's own vantage point fetches every minute */
  CHECKS?: string
  /** var: an https URL an edge serves (the probe device's edge_check_url) and a string its answer must hold: with it the Worker asks every edge over TLS, without it only a TCP connect */
  EDGE_CHECK_URL?: string
  EDGE_EXPECT?: string
  /** var: a URL that must answer for this Worker's own internet to count (rule 2) */
  NET_CHECK_URL?: string
  /** vars and a secret for mail over SMTP: the mail server's host name (port 465), its user, its password (MAIL_KEY) and the sender; mail is off without them */
  MAIL_HOST?: string
  MAIL_USER?: string
  /** the header the mail service reads to drop a mail it already took; none is sent without it */
  MAIL_IDEMPOTENCY_HEADER?: string
  MAIL_KEY?: string
  MAIL_FROM?: string
  /** var and secret: the server's managed node inventory (components of the relays and edges) and its bearer token */
  STATUS_NODES_URL?: string
  STATUS_NODES_TOKEN?: string
  /** secret: JSON {"deploy": "<key>"}: the key the deploy scripts sign their outcome with (lib/hub.ts) */
  HOST_KEYS?: string
  /** secret: the GitHub webhook's secret (POST /api/github); the route is absent without it */
  GITHUB_WEBHOOK_SECRET?: string
  /** vars: the Cloudflare Access team and application audience that guard /problems; the page is absent without them */
  ACCESS_TEAM?: string
  ACCESS_AUD?: string
  /** secret: where problem mail goes (lib/problems.ts RULES); it is off without it. Sender and mail server are the MAIL_* settings above */
  ALERT_MAIL_TO?: string
  /** secret: bearer token of the read-only alert log (GET /api/alerts); the route is absent without it */
  ALERTS_TOKEN?: string
  /** secret: the GlitchTip project DSN the Worker's own failures are reported to (lib/report.ts); nothing is reported without it */
  SENTRY_DSN?: string
  /** var: the deployed commit, set by deploy.sh; the release of reported events and of the uploaded source maps */
  RELEASE?: string
  /** var: the page's origin (the API is same-origin): confirm, unsubscribe and feed links */
  PUBLIC_ORIGIN?: string
}

/** The Worker's own vantage: the only one the public page is decided from. */
export const WORKER = "cloudflare"
/** `vantage`: the one vantage point that decides this unit; "@device" in the catalog means every registered probe device (lib/nodes.ts expands it to one unit per device,
 * `device` names it, `feed` is the unit name that device reports). `host`: set on a unit that is one managed node (lib/nodes.ts): the public page folds those into one row per region, only the admin view lists the host. */
export interface UnitSpec {
  id: string
  name?: string
  vantage: string
  slowMs: number
  host?: { region: string; region_name: string }
  feed?: string
  device?: string
  line?: boolean
}
/** `nodes`: one unit per managed node of that role, from the server's inventory (lib/nodes.ts), after the fixed `units`. */
export interface NodeUnits {
  role: "edge" | "relay"
  vantage: string
  slowMs: number
}
/** `admin`: decided from the probe device, listed only in the admin view and in our alerts, never on the public page or in incidents. */
export interface ComponentSpec {
  id: string
  name: string
  note: string
  /** What does not work while a region of this component is not well; "{region}" is its name. */
  impact?: { major: string; degraded: string }
  units: UnitSpec[]
  nodes?: NodeUnits
  admin?: true
}
export interface StatusNode {
  id: string
  role: "edge" | "relay"
  region: string
  region_name: string
  name: string
  host: string
  tcp_port: number
}
export interface Catalog {
  vantages: string[]
  components: ComponentSpec[]
}

export type Shown = UnitState | "maintenance"
export interface Incident {
  id: string
  title: string
  status: string
  components: string[]
  created: number
  updated: number
  resolved: number | null
  impact: Impact
  updates: { status: string; body: string; ts: number }[]
}
export interface Maintenance {
  id: string
  title: string
  body: string
  components: string[]
  starts: number
  ends: number
  created: number
}
export interface PublicComponent {
  id: string
  name: string
  note: string
  state: Shown
  since: number
  /** The component's checks, and one row per region. Only a region row has `days` (and is shown on the page): the checks are for the admin view. */
  units: {
    id: string
    name: string
    state: Shown
    since?: number
    impact?: string
    days?: UptimeDay[]
    uptime?: number | null
  }[]
  days: UptimeDay[]
  uptime: number | null
}
export interface Snapshot {
  at: number
  public: { components: PublicComponent[]; incidents: Incident[]; maintenance: Maintenance[] }
  admin: {
    evidence: Record<string, Evidence[]>
    vantages: { vantage: string; last: number | null; net_ok: boolean | null; build: string }[]
    /** every managed node's own unit (the public page shows one row per region instead) */
    hosts: { component: string; id: string; name: string; state: UnitState }[]
    /** the probe device's checks: what only we see (exec, ssh, send, ENV, temporary tunnels, the full node checks) */
    checks: { component: string; id: string; name: string; state: UnitState; device: string }[]
    subscribers: number
  }
}
export const IMPACTS = ["none", "minor", "major", "critical"] as const
export type Impact = (typeof IMPACTS)[number]
export const INCIDENT_STATUSES = ["investigating", "identified", "monitoring", "resolved"] as const
