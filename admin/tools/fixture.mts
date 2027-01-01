// A stand-in for the control plane and the status service, for looking at the panel without a server: believable data,
// checked against the server's own types. `check-admin.mjs` drives the panel against it, `shots.mjs` takes pictures.
// The operator session's name picks the role and how much there is: "admin", "support", "billing", "operations",
// "admin-none" (an empty Paperboat) and "admin-one" (one of everything).
import { selfhostFeatures, selfhostReads } from "./selfhost-fixture.mjs"
import { createHash } from "node:crypto"
import { readFileSync } from "node:fs"
import http from "node:http"
import type { components } from "../../packages/ui/lib/api-schema"

type S = components["schemas"]
type Role = S["OperatorMe"]["role"]

const minute = 60_000
const hour = 60 * minute
const day = 24 * hour
const ago = (ms: number) => new Date(Date.now() - ms).toISOString()
export const reference = (label: string) => {
  const h = createHash("sha1").update(label).digest("hex")
  return `support_${h.slice(0, 8)}-${h.slice(8, 12)}-4${h.slice(13, 16)}-8${h.slice(17, 20)}-${h.slice(20, 32)}`
}
const pick = <T,>(list: readonly T[], i: number): T => list[i % list.length]

const names = [
  "Mira Okonkwo",
  "Jonas Lindqvist",
  "Priya Raghunathan",
  "Tomasz Wiśniewski",
  "Aiko Tanabe",
  "Lucía Fernández de la Vega",
  "Samuel Adeyemi",
  "Hannah Vogt",
  "Bao Nguyen",
  "Élodie Marchand",
  "",
  "Alexandria Constantinopoulos-Featherstonehaugh",
]
const mail = (i: number) => {
  const name = pick(names, i)
  if (!name) return `contact+paperboat-evaluation-${i}@research.institute.example.org`
  const [first, last] = name
    .normalize("NFKD")
    .replaceAll(/[^A-Za-z -]/g, "")
    .toLowerCase()
    .split(" ")
  return `${first}.${last}${i >= names.length ? i : ""}@${pick(["example.com", "studio.example.net", "example.org"], i)}`
}
const person = (i: number): S["OperatorPerson"] => ({ id: `usr_${1000 + i}`, name: pick(names, i), email: mail(i) })
const versions = ["2026.12.20.1", "2026.12.20.1", "2026.12.20.1", "2026.12.11.2", "2026.11.28.1", "dev-4f1c2ab"]
const plans = ["", "pro-month", "", "", "pro-year", ""]

const user = (i: number): S["OperatorAccount"] => ({
  operator: false,
  id: person(i).id,
  display_name: person(i).name,
  primary_email: person(i).email,
  status: i === 3 ? "suspended" : "active",
  version: 4,
  plan: pick(plans, i),
  billing_state: i === 1 ? "past_due" : pick(plans, i) ? "active" : "free",
  machines: pick([3, 1, 0, 12, 2], i),
  last_seen_at: ago(i * 47 * minute + 2 * minute),
  created_at: ago(i * 1.4 * day + hour),
  ...(i === 3 && { ban_reason: "Sent phishing mail from two machines", banned_at: ago(2 * day) }),
})

const teamNames = [
  "Northwind Robotics",
  "Kestrel Labs",
  "",
  "Blue Harbour Logistics & Freight Forwarding",
  "Papaya",
  "Observatory",
]
const team = (i: number): S["OperatorTeam"] => ({
  id: `team_${200 + i}`,
  name: pick(teamNames, i),
  owner: person(i + 1),
  generation: 2,
  suspended: i === 4,
  plan: i % 3 === 2 ? "" : "team-month",
  billing_state: i === 4 ? "unpaid" : i % 3 === 2 ? "free" : "active",
  seats: pick([12, 5, 1, 48], i),
  members: pick([9, 5, 1, 41], i),
  machines: pick([22, 4, 0, 130], i),
  created_at: ago(i * 3.2 * day + 5 * hour),
})

const machineNames = [
  "mira-macbook",
  "build-01",
  "gpu-rig",
  "raspberrypi",
  "WIN-STUDIO",
  "staging-frankfurt-with-a-very-long-name-01",
]
const machine = (i: number): S["OperatorMachine"] => ({
  id: `host_${300 + i}`,
  alias: pick(machineNames, i) + (i >= machineNames.length ? `-${i}` : ""),
  owner: person(i % 7),
  ...(i % 4 === 1 && { team_id: "team_200", team_name: teamNames[0] }),
  platform: pick(["darwin", "linux", "linux", "linux", "windows"] as const, i),
  architecture: pick(["arm64", "amd64", "amd64", "arm64"], i),
  state: "active",
  ready: i % 3 !== 2,
  last_seen_at: ago(i % 3 === 2 ? i * 9 * hour : 20_000),
  created_at: ago(i * day),
  version: pick(versions, i),
  too_old: pick(versions, i) === "2026.11.28.1",
  ...(i === 3 && { update_target: "2026.12.20.1", update_state: "failed", update_error: "not_enough_disk_space" }),
  ...(i === 9 && { update_target: "2026.12.20.1", update_state: "rolled_back", update_error: "did_not_start" }),
})

const tunnel = (i: number): S["OperatorTunnel"] => ({
  id: `tun_${400 + i}`,
  name: pick(["Shop demo", "api", "", "Webhook receiver"], i),
  address: `${pick(["shop-demo", "api-k3x9", "calm-river-28", "hooks"], i)}${i > 3 ? i : ""}.tunnels.example.test`,
  state: i === 1 ? "paused" : "active",
  access: pick(["public", "private", "team"] as const, i),
  generation: 3,
  blocked: i === 2,
  owner: person(0),
  machine_id: "host_300",
  machine_name: "mira-macbook",
  created_at: ago(i * 5 * hour + hour),
})

const report = (i: number): S["AbuseReport"] => ({
  id: `abuse_${reference(`r${i}`).slice(8)}`,
  hostname: pick(
    ["secure-login-verify.tunnels.example.test", "free-games.tunnels.example.test", "parcel-2231.tunnels.example.test"],
    i,
  ),
  url: `https://${pick(["secure-login-verify", "free-games", "parcel-2231"], i)}.tunnels.example.test/account/confirm?id=${i}`,
  reason: pick(["phishing", "malware", "spam", "other"] as const, i),
  details: pick(
    [
      "It copies our bank’s sign-in page and asks for the card PIN. Customers got the link by text message this morning.",
      "The download is flagged by three scanners.",
      "",
    ],
    i,
  ),
  reporter_email: i % 2 ? "" : "abuse@bank.example.com",
  status: i < 4 ? "open" : i % 2 ? "actioned" : "dismissed",
  created_at: ago(i * 3 * hour + 12 * minute),
  ...(i % 3 !== 2 && { owner: person(i + 2) }),
  ...(i >= 4 && {
    triaged_by: "Clara Jensen",
    triaged_at: ago(i * 2 * hour),
    triage_note: "Checked the page and its owner.",
  }),
})

const block = (i: number): S["OperatorBlock"] => ({
  id: `blk_${i}`,
  kind: i % 2 ? "ip" : "address",
  value:
    i % 2
      ? pick(["198.51.100.0/24", "2001:db8:44::/48", "192.0.2.7"], i)
      : pick(["parcel-2231.tunnels.example.test", "casino-bonus.tunnels.example.test"], i / 2),
  reason: pick(["Copies a bank’s sign-in page", "Thousands of sign-ups in an hour", "Spreads malware"], i),
  legal: i === 2,
  ...(i % 2 === 0 && { owner: person(i + 4) }),
  blocked_by: "Clara Jensen",
  created_at: ago(i * 9 * hour + hour),
  ...(i === 1 && { expires_at: new Date(Date.now() + 6 * day).toISOString() }),
  running: true,
  revision: 2,
})

const region = (id: string, display_name: string, over: Partial<S["OperatorRegion"]> = {}): S["OperatorRegion"] => ({
  id,
  display_name,
  node_prefix: id,
  enabled: true,
  revision: 3,
  updated_at: ago(day),
  servers: 2,
  down: 0,
  machines: 412,
  bytes_month: 3.1e12,
  load_percent: 34,
  ...over,
})
const node = (
  over: Partial<S["OperatorNode"]> & Pick<S["OperatorNode"], "id" | "endpoint_host" | "roles">,
): S["OperatorNode"] => ({
  region_id: "eu",
  edge_pool: "eu",
  failure_domain: "a",
  state: "active",
  endpoint_tcp_port: 443,
  endpoint_quic_port: 443,
  transports: ["quic"],
  revision: 7,
  node_generation: 1,
  observed_at: ago(5000),
  registry_expires_at: new Date(Date.now() + minute).toISOString(),
  ready: true,
  protocol_version: "1",
  carriers: 210,
  load_percent: 31,
  in_rotation: true,
  drained: false,
  ingress_verified: true,
  version: "2026.12.20.1",
  bytes_month: 1.2e12,
  ...over,
})
const installation = (
  id: string,
  node_id: string,
  endpoint_host: string,
  over: Partial<S["SelfhostInstallation"]> = {},
): S["SelfhostInstallation"] => ({
  installation_id: id,
  node_id,
  endpoint_host,
  name: endpoint_host.split(".")[0].replace("eu-", ""),
  capability: node_id.startsWith("relay") ? "relay" : "tunnel",
  ready: true,
  draining: false,
  trust_notice: "",
  scope_kind: "global",
  scope_id: "",
  enrollment_state: "enrolled",
  last_heartbeat_at: ago(4000),
  version: "2026.12.20.1",
  region: "eu",
  ...over,
})
// shared/edgeports ServerPorts
export const portRules = (tunnels: boolean, relay: boolean, closed: string[] = []): S["SelfhostServerPort"][] =>
  (
    [
      ["tcp", "7277", "pairing"],
      ...(tunnels
        ? [
            ["tcp", "443", "https"],
            ["udp", "443", "http3"],
            ["tcp", "80", "http"],
            ["tcp", "7272", "carrier"],
            ["udp", "7273", "carrier"],
            ["tcp", "10000-59999", "tcp_tunnels"],
            ["udp", "10000-59999", "udp_tunnels"],
          ]
        : []),
      ...(relay
        ? [
            ["tcp", "7274", "relay"],
            ["udp", "7274", "relay_address"],
            ["udp", "7275", "relay"],
          ]
        : []),
    ] as [S["SelfhostServerPort"]["protocol"], string, S["SelfhostServerPort"]["use"]][]
  ).map(([protocol, ports, use]) => ({
    protocol,
    ports,
    use,
    state: closed.includes(`${protocol} ${ports}`) ? "closed" : "open",
  }))
/** A node for everyone as its install line added it: one server, two nodes. */
export const selfhostServer = (
  id: string,
  name: string,
  region: string,
  node_ids: string[],
  over: Partial<S["SelfhostServer"]> = {},
): S["SelfhostServer"] => ({
  server_id: `srv_${id}`,
  id,
  name,
  region,
  address: "203.0.113.7",
  created_at: ago(30 * day),
  paired: true,
  last_seen_at: ago(4000),
  version: "2026.12.20.1",
  tunnels: { on: true, ready: true },
  relay: { on: true, ready: true },
  node_ids,
  ports: { rules: portRules(true, true), checked_at: ago(5 * minute), checking: false },
  ...over,
})
const hosts = [
  "eu-helsinki-1.nodes.example.test",
  "eu-helsinki-2.nodes.example.test",
  "eu-frankfurt-1.nodes.example.test",
]
const nodes = [
  node({ id: "relay_1", endpoint_host: hosts[0], roles: ["relay"] }),
  node({ id: "edge_1", endpoint_host: hosts[0], roles: ["edge"], carriers: 88, load_percent: 22 }),
  node({ id: "relay_2", endpoint_host: hosts[1], roles: ["relay"], version: "2026.12.11.2" }),
  node({ id: "edge_2", endpoint_host: hosts[1], roles: ["edge"], carriers: 40, version: "2026.12.11.2" }),
  node({
    id: "relay_3",
    endpoint_host: hosts[2],
    roles: ["relay"],
    ready: false,
    state: "active",
    carriers: 0,
    load_percent: undefined,
  }),
  node({
    id: "edge_3",
    endpoint_host: hosts[2],
    roles: ["edge"],
    ready: false,
    state: "active",
    carriers: 0,
    load_percent: undefined,
  }),
]

const event = (i: number): S["OperatorAuditEvent"] => {
  const kinds: Partial<S["OperatorAuditEvent"]>[] = [
    {
      action: "user.banned",
      phrase: "banned",
      area: "account",
      target: { kind: "account", id: "usr_1003", name: mail(3), display_name: names[3] },
      reason: "Sent phishing mail from two machines",
      note: "Third report this week.",
      changes: [{ field: "status", before: "active", after: "banned" }],
    },
    {
      action: "region.changed",
      phrase: "changed the region",
      area: "operators",
      target: { kind: "region", id: "eu", name: "Europe" },
      changes: [{ field: "display_name", before: "EU", after: "Europe" }],
    },
    {
      action: "hostname.blocked",
      phrase: "blocked the address",
      area: "network",
      target: { kind: "hostname", id: "parcel-2231.tunnels.example.test", name: "parcel-2231.tunnels.example.test" },
      reason: "Copies a bank’s sign-in page",
    },
    {
      action: "machine.removed",
      phrase: "removed the machine",
      area: "machines",
      actor: { kind: "user", id: "usr_1000", email: mail(0), display_name: names[0] },
      target: { kind: "machine", id: "host_309", name: "raspberrypi-9" },
    },
    {
      action: "operator.disabled",
      phrase: "disabled the operator",
      area: "operators",
      target: { kind: "operator", id: "operator_x", name: "former@example.test", display_name: "Peter Novak" },
      result: "denied",
      reason: "forbidden",
    },
    {
      action: "node.drained",
      phrase: "finished emptying the node",
      area: "operators",
      actor: { kind: "system", id: "" },
      target: { kind: "node", id: "relay_2", name: hosts[1] },
    },
    {
      action: "user.signed_in",
      phrase: "signed in",
      area: "account",
      actor: {
        kind: "user",
        id: "user_10000000-0000-4000-8000-000000000042",
        email: mail(11),
        display_name: names[11],
      },
      target: {
        kind: "user",
        id: "user_10000000-0000-4000-8000-000000000042",
        name: mail(11),
        display_name: names[11],
      },
    },
    {
      action: "cli.signed_out",
      phrase: "signed out a CLI",
      area: "account",
      actor: { kind: "user", id: "usr_1000", email: mail(0), display_name: names[0] },
      target: { kind: "client_session", id: "session_dd2ed3a5-85d9-4b02-bfa0-9c9d0bb0655c" },
    },
    {
      action: "team.banned",
      phrase: "banned",
      area: "team",
      target: { kind: "team", id: "team_203", name: teamNames[3] },
    },
    {
      action: "machine.renamed",
      phrase: "renamed the machine",
      area: "machines",
      actor: { kind: "user", id: "usr_1001", email: mail(1), display_name: names[1] },
      target: { kind: "machine", id: "host_305", name: machineNames[5] },
    },
  ]
  return {
    id: `evt_${i}`,
    occurred_at: ago(i * 37 * minute + minute),
    workspace: "",
    action: "",
    area: "other",
    phrase: "",
    actor: { kind: "operator", id: "operator_root", email: "root@example.test", display_name: "Ravi Menon" },
    target: { kind: "", id: "" },
    result: "success",
    ip: "203.0.113.24",
    user_agent: "Firefox 145 on macOS",
    request_id: `req_${i}`,
    details: {},
    ...pick(kinds, i),
  }
}

const product = (
  code: string,
  display_name: string,
  catalog_type: string,
  unit_amount: number,
  interval: S["AdminBillingProduct"]["interval"],
  over: Partial<S["AdminBillingProduct"]> = {},
): S["AdminBillingProduct"] => ({
  code,
  display_name,
  catalog_type,
  price_id: `price_${code}`,
  product_id: `prod_${code}`,
  unit_amount,
  currency: "usd",
  interval,
  active: true,
  version: 2,
  price_verified: true,
  bytes_amount: null,
  ...over,
})

const days = (n: number, value: (i: number) => number) =>
  Array.from({ length: n }, (_, i) => ({
    day: ago((n - 1 - i) * day).slice(0, 10),
    n: Math.max(0, Math.round(value(i))),
  }))

/** What one kind of session sees; writes change it, so the next read shows them. */
function worldOf(size: "many" | "one" | "none") {
  const some = <T,>(n: number, make: (i: number) => T): T[] =>
    Array.from({ length: size === "many" ? n : size === "one" ? 1 : 0 }, (_, i) => make(i))
  const has = size !== "none"
  const problem = (
    seq: number,
    title: string,
    detail: string,
    level: "now" | "today" | "later",
    since: number,
    muted = 0,
  ) => ({
    seq,
    key: `problem:${seq}`,
    title,
    detail,
    link: "",
    level,
    since: Date.now() - since,
    ended: null as number | null,
    muted,
  })
  return {
    size,
    users: some(120, user),
    invitations: [] as S["OperatorInvitation"][],
    teams: some(34, team),
    machines: some(120, machine),
    tunnels: some(6, tunnel),
    reports: some(13, report),
    blocks: some(7, block),
    regions: has
      ? [
          region("eu", "Europe", { servers: 3, down: 1 }),
          ...(size === "many"
            ? [
                region("us-east", "US East", { machines: 890, load_percent: 71, bytes_month: 9.4e12 }),
                region("asia-southeast", "Southeast Asia", {
                  machines: 77,
                  load_percent: 12,
                  bytes_month: 2.2e11,
                  servers: 1,
                }),
                region("sa", "South America", {
                  enabled: false,
                  machines: 0,
                  servers: 1,
                  bytes_month: 0,
                  load_percent: undefined,
                }),
              ]
            : []),
        ]
      : [],
    nodes: has ? structuredClone(size === "many" ? nodes : nodes.slice(0, 2)) : [],
    servers: has
      ? [
          selfhostServer("eu-helsinki-1", "Helsinki 1", "eu", ["relay_1", "edge_1"]),
          ...(size === "many"
            ? [
                selfhostServer("eu-helsinki-2", "Helsinki 2", "eu", ["relay_2", "edge_2"], {
                  version: "2026.12.11.2",
                  update_available: "2026.12.20.1",
                }),
                selfhostServer("eu-frankfurt-1", "Frankfurt 1", "eu", ["relay_3", "edge_3"], {
                  tunnels: { on: true, ready: false },
                  relay: { on: true, ready: false },
                }),
              ]
            : []),
        ]
      : [],
    join: undefined as S["SelfhostJoin"] | undefined,
    joining: { region: "", node_id: "", name: "" },
    privateDomains: [] as S["WorkspaceDomain"][],
    mainServers: [
      {
        id: "srv_1",
        region: "hel",
        state: "active",
        version: "2026.12.20.1",
        commit: "4f1c2ab",
        started_at: ago(3 * day),
        last_seen_at: ago(4000),
        healthy: true,
        public_address: "203.0.113.10",
      },
      ...(size === "many"
        ? [
            {
              id: "srv_2",
              region: "hel",
              state: "draining",
              version: "2026.12.11.2",
              commit: "11ab2cd",
              started_at: ago(12 * day),
              last_seen_at: ago(4000),
              healthy: true,
              public_address: "203.0.113.11",
            } as const,
          ]
        : []),
    ] as S["ServerNode"][],
    events: some(130, event),
    operators: [
      {
        id: "operator_root",
        email: "root@example.test",
        name: "Ravi Menon",
        role: "admin",
        status: "active",
        mfa_enrolled: true,
        invited: false,
        live_sessions: 1,
        last_sign_in_at: ago(hour),
        created_at: ago(200 * day),
      },
      ...(size === "many"
        ? ([
            {
              id: "operator_ops",
              email: "ops@example.test",
              name: "Clara Jensen",
              role: "operations",
              status: "active",
              mfa_enrolled: true,
              invited: false,
              live_sessions: 2,
              last_sign_in_at: ago(3 * hour),
              created_at: ago(90 * day),
            },
            {
              id: "operator_new",
              email: "new.colleague@example.test",
              name: "",
              role: "support",
              status: "active",
              mfa_enrolled: false,
              invited: true,
              live_sessions: 0,
              created_at: ago(5 * hour),
            },
            {
              id: "operator_old",
              email: "former@example.test",
              name: "Peter Novak",
              role: "billing",
              status: "disabled",
              mfa_enrolled: true,
              invited: false,
              live_sessions: 0,
              last_sign_in_at: ago(40 * day),
              created_at: ago(180 * day),
            },
          ] as const)
        : []),
    ] as S["OperatorSummary"][],
    products: has
      ? [
          product("pro-month", "Pro", "personal_subscription", 800, "month"),
          product("pro-year", "Pro, yearly", "personal_subscription", 8000, "year"),
          product("team-month", "Team, per seat", "team_subscription", 1500, "month"),
          product("team-year", "Team, per seat, yearly", "team_subscription", 15000, "year"),
          product("addon-saml-month", "SAML", "team_addon", 12500, "month"),
          product("addon-saml-year", "SAML, yearly", "team_addon", 125000, "year"),
          product("topup", "100 GB more", "top_up", 500, "one_time", { bytes_amount: 1e11 }),
        ]
      : [],
    plans: [
      {
        plan: "free",
        limits: {
          traffic_bytes: 5e9,
          machines: 100,
          publications: 10,
          browser_terminals: 10,
          raw_tunnels: 0,
          viewers_per_shared_terminal: 50,
          relay_mbit: 10,
          slow_mbit: 0.512,
        },
        price_month: null,
        price_year: null,
        revision: 1,
      },
      {
        plan: "pro",
        limits: {
          traffic_bytes: 1e11,
          machines: 1000,
          publications: 100,
          browser_terminals: 100,
          raw_tunnels: 10,
          viewers_per_shared_terminal: 50,
          relay_mbit: 100,
          slow_mbit: 1,
        },
        price_month: 800,
        price_year: 8000,
        revision: 4,
      },
      {
        plan: "team",
        limits: {
          traffic_bytes: 1e11,
          machines: 10000,
          publications: 10000,
          browser_terminals: 1000,
          raw_tunnels: 10,
          viewers_per_shared_terminal: 50,
          relay_mbit: 100,
          slow_mbit: 1,
        },
        price_month: 1500,
        price_year: 15000,
        revision: 2,
      },
    ] as S["AdminPlan"][],
    announcements: has
      ? (
          [
            {
              id: "ann_1",
              kind: "banner",
              title: "Short maintenance on Sunday",
              body: "Tunnels pause for about a minute between 06:00 and 06:10 UTC.",
              severity: "warning",
              dismissible: true,
              audience_kind: "all",
              starts_at: ago(3 * hour),
              ends_at: new Date(Date.now() + 2 * day).toISOString(),
              created_by: "root@example.test",
              created_at: ago(4 * hour),
              updated_at: ago(4 * hour),
              state: "live",
              reads: 0,
              dismissals: 214,
            },
            {
              id: "ann_2",
              kind: "notice",
              title: "New region: Southeast Asia",
              body: "Machines nearby use it by themselves.",
              link_url: "/network/regions",
              severity: "info",
              dismissible: true,
              audience_kind: "plan",
              audience_value: "team",
              starts_at: ago(6 * day),
              created_by: "root@example.test",
              created_at: ago(6 * day),
              updated_at: ago(6 * day),
              state: "live",
              reads: 1290,
              dismissals: 0,
            },
            {
              id: "ann_3",
              kind: "notice",
              title: "Please update your node oslo-1",
              body: "It runs 2026.11.28.1, 2026.12.20.1 is out.",
              severity: "info",
              dismissible: true,
              audience_kind: "team",
              audience_value: "team_200",
              starts_at: ago(9 * day),
              ends_at: ago(2 * day),
              created_by: "ops@example.test",
              created_at: ago(9 * day),
              updated_at: ago(9 * day),
              state: "ended",
              reads: 3,
              dismissals: 0,
            },
          ] as S["OperatorAnnouncement"][]
        ).slice(0, size === "many" ? 3 : 1)
      : [],
    mails: (size === "many"
      ? [
          {
            id: "ntc_1",
            kind: "terms_change",
            audience_kind: "all",
            subject: "Our terms change on 1 February",
            html: "",
            recipients: 18432,
            created_by: "root@example.test",
            created_at: ago(20 * day),
          },
        ]
      : []) as S["OperatorNotice"][],
    floors: {
      pb: {
        minimum_version: size === "many" ? "2026.11.1.1" : "",
        reason: size === "many" ? "Older versions lose their connection when a server restarts." : "",
        ...(size === "many" && { enforce_at: ago(30 * day) }),
      },
    } as Record<string, Partial<S["AdminClientUpdatePolicy"]>>,
    emergency: { ready: false, own: false, run: undefined as S["BreakGlassRun"] | undefined },
    maintenance: { on: false, text: "", servers: 3, servers_on: 0, servers_on_by_file: [] } as S["MaintenanceStatus"],
    bell: {
      notices: has
        ? [
            {
              id: "ann_passkey",
              title: "A passkey for the admin panel was added",
              body: "Not you? Check your passkeys.",
              link_url: "/settings?tab=me",
              sent_at: new Date(Date.now() - 12 * minute).toISOString(),
              read: false,
            },
          ]
        : [],
      read: [],
    } as S["AdminBell"],
    problems: has
      ? [
          problem(
            1,
            "Server in Frankfurt is not answering",
            "No report for 5 minutes, and no answer from outside.",
            "now",
            6 * minute,
          ),
          ...(size === "many"
            ? [
                problem(
                  2,
                  "Tests fail on main",
                  "The test workflow has been red since the last commit.",
                  "today",
                  3 * hour,
                ),
                problem(3, "Database disk is 82% full", "Full in about 9 days.", "later", 2 * day, 1),
              ]
            : []),
        ]
      : [],
    fixed:
      size === "many"
        ? [
            {
              ...problem(4, "Console error on the Tunnels page", "Seen 14 times in an hour.", "today", 6 * hour),
              ended: Date.now() - 5.2 * hour,
            },
          ]
        : [],
    stuck: size === "many",
    incidents: [] as {
      id: string
      title: string
      status: string
      impact: string
      components: string[]
      created: number
      updates: { status: string; body: string; ts: number }[]
    }[],
  }
}
export type World = ReturnType<typeof worldOf>

/** A small company's own server: what its lists hold is what its overview counts. */
function ownServer(w: World): World {
  const machines = w.machines.slice(0, 9).map((m, i) => ({
    ...m,
    owner: person(i % 6),
    created_at: ago(i * 11 * day + hour),
    version: i % 4 === 3 ? "2026.12.23" : "2026.12.30",
    too_old: false,
    update_target: undefined,
    update_state: undefined,
    update_error: undefined,
  }))
  const users = w.users.slice(0, 8).map((u, i) => ({
    ...u,
    // The last two signed up by themselves and wait for an admin.
    status: i < 6 ? u.status : "waiting",
    plan: "",
    billing_state: "free" as const,
    machines: machines.filter((m) => m.owner?.id === u.id).length,
    created_at: ago(i * 9 * day + hour),
  }))
  const teams = w.teams.slice(0, 2).map((t, i) => ({
    ...t,
    plan: "",
    billing_state: "free" as const,
    seats: [4, 2][i],
    members: [4, 2][i],
    machines: machines.filter((m) => m.team_id === t.id).length,
    created_at: ago((i + 1) * 20 * day),
  }))
  const places = [
    ["fra", "Frankfurt", 5, "2026.12.30"],
    ["bom", "Mumbai", 3, "2026.12.23"],
    ["iad", "Virginia", 1, "2026.12.23"],
  ] as const
  const regions = places.map(([id, name, reached]) =>
    region(id, name, { servers: 1, machines: reached, load_percent: 6, bytes_month: reached * 4.5e9 }),
  )
  const nodes = places.flatMap(([id, name, , version]) =>
    (["relay", "edge"] as const).map((role) =>
      node({
        id: `${role}_${id}`,
        endpoint_host: `${id}-1.nodes.example.test`,
        roles: [role],
        region_id: id,
        edge_pool: id,
        version,
        carriers: 6,
        load_percent: 6,
      }),
    ),
  )
  const servers = places.map(([id, name, , version]) =>
    selfhostServer(`${id}-1`, name, id, [`relay_${id}`, `edge_${id}`], { version }),
  )
  const mainServers = w.mainServers.slice(0, 1).map((server) => ({ ...server, region: "fra", version: "2026.12.30" }))
  const announcements = w.announcements.filter((a) => a.audience_kind !== "plan")
  return {
    ...w,
    announcements,
    machines,
    users,
    invitations: [
      { id: "link_fixture", email: "nadia.haddad@example.test", sent_at: ago(2 * hour), expires_at: ago(-7 * day) },
      {
        id: "invitation_fixture",
        email: "tom.berg@example.test",
        team_id: teams[0].id,
        team_name: teams[0].name || teams[0].id,
        sent_at: ago(3 * day),
        expires_at: ago(-4 * day),
      },
    ],
    teams,
    regions,
    nodes,
    servers,
    mainServers,
    tunnels: w.tunnels.slice(0, 3),
    reports: [],
    blocks: [],
    problems: [],
    fixed: [],
  }
}

const versionsRows = (w: World): S["OperatorFleetVersionRow"][] =>
  w.size === "none"
    ? []
    : [
        ["linux", versions[0], 612],
        ["darwin", versions[0], 344],
        ["windows", versions[0], 121],
        ["linux", "2026.12.11.2", 190],
        ["darwin", "2026.12.11.2", 41],
        ["linux", "2026.11.28.1", 37],
        ["linux", "dev-4f1c2ab", 4],
      ].map(([platform, version, machines]) => ({
        platform: String(platform),
        version: String(version),
        official: !String(version).startsWith("dev"),
        machines: Number(machines),
        online: Math.round(Number(machines) * 0.7),
        users: Number(machines),
        teams: 3,
      }))

const checks = (ready: boolean): S["BreakGlassCheck"][] => [
  { name: "mint signing keys", ok: ready, detail: "1 published" },
  { name: "session keys", ok: true, detail: "2 keys configured" },
  { name: "encryption key ring", ok: ready, detail: "1 key in the ring" },
]
const preview = (ready: boolean, own = false): S["BreakGlassPreview"] => ({
  accounts_with_ssh_ca: 900,
  ssh_cas: 900,
  accounts_mid_rotation: 0,
  machines: 1349,
  machines_expected_to_pick_up: 988,
  sessions_and_tokens_to_revoke: { browser_sessions: 2100, cli_sessions: 1400, api_tokens: 88 },
  other_operator_sessions_to_revoke: 2,
  sealed_rows_to_reseal: { recipes: 40 },
  mint_active_key: "2026-12",
  mint_keys_published: ["2026-12", "2026-06"],
  mint_keys_to_withdraw: ["2026-06"],
  mint_withdraw_after_minutes: 65,
  encryption_key_ids: ["a"],
  session_key_ids: ["b", "c"],
  client_update_floor_now: "",
  checks: checks(ready),
  own_keys: own,
  third_party_checklist: [
    {
      name: "Stripe",
      what: "API key and webhook signing secret",
      where: "Stripe dashboard, Developers",
      link: "https://stripe.example.test",
    },
    { name: "Database", what: "role password and DSN", where: "the database provider", link: "" },
  ],
})
const stageNames = ["publish", "pickup", "switch", "revoke", "reseal", "floor", "retire"] as const
/** An emergency run standing at a step, or finished. */
export const emergencyRun = (at: (typeof stageNames)[number] | "done", own = false): S["BreakGlassRun"] => ({
  id: "bg_1",
  state: at === "done" ? "done" : "running",
  operator_id: "operator_root",
  reason: "A laptop with the deploy key was stolen",
  preview: preview(true, own),
  stages: stageNames.map((name, i) => ({
    name,
    state:
      name === "floor"
        ? "skipped"
        : at === "done" || i < stageNames.indexOf(at)
          ? "done"
          : name === at
            ? "running"
            : "pending",
    detail: {},
  })),
  started_at: ago(14 * minute),
  updated_at: ago(5000),
  ...(at === "done" && { finished_at: ago(3 * hour) }),
  ...(at === "pickup" && {
    pickups: {
      pickup: {
        since: ago(12 * minute),
        expected: 988,
        picked_up: 985,
        machines: [0, 1, 2].map((i) => ({
          machine_id: `host_${300 + i}`,
          name: machineNames[i],
          platform: "linux",
          fetched_at: ago(9 * minute),
          picked_up: false,
        })),
      },
    },
  }),
})

/** The event the tracker does not answer for, shown below the record of reference("down"). */
const downEvent = "d".repeat(32)

/** One issue of the error tracker with a stack longer than what is open at first, and lines wider than a phone. */
const trackerDetail = (issue: string): S["SentryDetail"] => ({
  project: "paperboat-server",
  id: issue,
  short_id: "PAPERBOAT-SERVER-41",
  title: "internal_error: network_timeout",
  url: `https://errors.example.test/org/issues/${issue}`,
  level: "error",
  status: "unresolved",
  count: 214,
  first_seen: ago(2 * day),
  last_seen: ago(4 * minute),
  type: "internal_error",
  value: "network_timeout",
  release: "2026.12.20.1",
  environment: "production",
  frames: [
    ["(*Gateway).openThroughRelayWithRetryAndBackoff", "server/internal/gateway/gateway_terminal_relay.go", 214],
    ["(*Gateway).Open", "server/internal/gateway/gateway.go", 131],
    ["(*Server).openTerminal", "server/internal/httpapi/terminal_handlers.go", 88],
    ["operatorGuard.func1", "server/internal/httpapi/operator_handlers.go", 268],
    ["HandlerFunc.ServeHTTP", "net/http/server.go", 2294],
    ["(*ServeMux).ServeHTTP", "net/http/server.go", 2822],
    ["withSupport.func1", "server/internal/httpapi/support_handlers.go", 81],
    ["withTimeout.func1.1", "server/internal/httpapi/router_02.go", 74],
    ["goexit", "asm_amd64.s", 1700],
  ].map(([name, file, line], i) => ({
    function: String(name),
    file: String(file),
    line: Number(line),
    in_app: i !== 4 && i !== 5,
  })),
  tags: {
    cause: "network_timeout",
    component: "server",
    error_chain: "fmt.wrapError,net.OpError,os.SyscallError,syscall.Errno",
    error_message: "dial machine over relay: i/o timeout",
    error_type: "net.OpError",
    operation: "http_terminal",
    outcome: "failed",
    region: "eu",
    stage: "connect",
    support_reference: reference("err"),
  },
  breadcrumbs: [
    { time: ago(5 * minute), category: "log", message: "relay chosen" },
    { time: ago(4 * minute), category: "log", message: "dialing the machine through the relay, second attempt" },
  ],
})

type Answer = { status: number; code: string; message: string }
const refuse = (status: number, code: string, message: string): Answer => ({ status, code, message })
const missing = refuse(404, "not_found", "The requested resource was not found.")

/** A page of a list as the server cuts it: `limit` and the id its cursor names, after which it goes on. */
function paged<T>(items: T[], url: URL, id: (item: T) => string): { items: T[]; total: number; next_cursor?: string } {
  const after = url.searchParams.get("cursor")
  const limit = Number(url.searchParams.get("limit") ?? 50)
  const from = after ? items.findIndex((item) => id(item) === after) + 1 : 0
  const rows = items.slice(from, from + limit)
  const next = from + limit < items.length ? { next_cursor: id(rows[rows.length - 1]) } : {}
  return { items: rows, total: items.length, ...next }
}
const matches = (q: string | null, ...fields: string[]) =>
  !q || fields.some((f) => f.toLowerCase().includes(q.toLowerCase()))

const installationsPage = (rows: S["SelfhostInstallation"][]) => ({
  items: rows,
  pagination: { limit: 200, offset: 0, total: rows.length, next_offset: null },
  counts: { ready: rows.length, enrolled: rows.length, pending: 0 },
})
/** The server a customer runs for their own region. */
const customerServers = () => [
  installation("inst_own", "relay_own", "relay.customer.example.com", {
    name: "oslo-1",
    scope_kind: "account",
    scope_id: "usr_1000",
    region: "Office",
    version: "2026.11.28.1",
    update_available: "2026.12.20.1",
  }),
]

function read(w: World, url: URL, session: string): unknown {
  const q = (name: string) => url.searchParams.get(name)
  const p = url.pathname.replace("/v1/admin/", "")
  const [area, id, sub] = p.split("/").map(decodeURIComponent)
  switch (area) {
    case "bell":
      return w.bell
    case "users":
      return id === "invitations" && !sub
        ? paged(
            w.invitations.filter((i) => matches(q("q"), i.email)),
            url,
            (i) => i.id,
          )
        : missing
    case "accounts": {
      if (!id)
        return paged(
          w.users.filter(
            (u) =>
              matches(q("q"), u.display_name, u.primary_email) &&
              (!q("state") ||
                (q("state") === "unpaid"
                  ? u.billing_state === "past_due"
                  : u.status === { banned: "suspended", waiting: "waiting" }[q("state")!])) &&
              (!q("plan") || (q("plan") === "free") === !u.plan),
          ),
          url,
          (u) => u.id,
        )
      const found = w.users.find((u) => u.id === id)
      if (!found) return missing
      if (sub === "servers") return installationsPage(customerServers())
      if (sub === "sessions")
        return paged(
          [
            {
              id: "s1",
              kind: "browser",
              name: "Firefox on macOS",
              os: "darwin",
              used_at: ago(3 * minute),
              created_at: ago(9 * day),
            },
            {
              id: "s2",
              kind: "app",
              name: "Pixel 9",
              os: "android",
              used_at: ago(5 * hour),
              created_at: ago(30 * day),
            },
            { id: "s3", kind: "cli", name: "pb on mira-macbook", used_at: ago(day), created_at: ago(60 * day) },
          ] satisfies S["OperatorCustomerSession"][],
          url,
          (s) => s.id,
        )
      if (sub === "ips")
        return {
          account_id: id,
          ips: [
            { ip: "203.0.113.24", last_seen: ago(3 * minute), count: 41, blocked: false, own: false },
            { ip: "2001:db8:44::9", last_seen: ago(3 * day), count: 2, blocked: true, own: false },
          ],
        } satisfies S["OperatorAccountIPs"]
      return {
        ...found,
        teams: [{ id: "team_200", name: "Northwind Robotics", role: "admin" }],
        email_verified: true,
        open_abuse_reports: id === "usr_1003" ? 2 : 0,
        ...(found.plan && {
          billing: {
            workspace_id: `personal:${id}`,
            product_code: found.plan,
            state: found.billing_state,
            quantity: 1,
            period_start: ago(12 * day),
            period_end: new Date(Date.now() + 18 * day).toISOString(),
            cancel_at_period_end: false,
            granted: false,
            revision: 2,
            provider_customer_id: "cus_R4x81a",
          },
        }),
      } satisfies S["OperatorAccountRecord"]
    }
    case "teams": {
      if (!id)
        return paged(
          w.teams.filter(
            (t) =>
              matches(q("q"), t.name, t.owner.email, t.owner.name) &&
              (q("state") !== "unpaid" || t.billing_state === "unpaid"),
          ),
          url,
          (t) => t.id,
        )
      const found = w.teams.find((t) => t.id === id)
      if (!found) return missing
      if (sub === "servers") return installationsPage(customerServers())
      if (sub === "members")
        return paged(
          Array.from({ length: found.members }, (_, i): S["OperatorTeamMember"] => ({
            ...person(i),
            role: i === 1 ? "owner" : i % 4 ? "member" : "admin",
            joined_at: ago(i * 6 * day),
          })),
          url,
          (m) => m.id,
        )
      return {
        ...found,
        open_abuse_reports: 0,
        ...(found.plan && {
          billing: {
            workspace_id: `team:${id}`,
            product_code: found.plan,
            state: found.billing_state,
            quantity: found.seats,
            period_start: ago(4 * day),
            period_end: new Date(Date.now() + 26 * day).toISOString(),
            cancel_at_period_end: false,
            granted: false,
            revision: 1,
            provider_customer_id: "cus_T77",
          },
        }),
      } satisfies S["OperatorTeamRecord"]
    }
    case "machines": {
      if (!id) {
        const rows = w.machines.filter(
          (m) =>
            matches(q("q"), m.alias, m.owner.email) &&
            (!q("platform") || m.platform === q("platform")) &&
            (!q("version") || m.version === q("version")) &&
            (!q("state") || (q("state") === "online") === m.ready) &&
            (!q("update") || m.update_state) &&
            (!q("account") || m.owner.id === q("account")) &&
            (!q("team") || m.team_id === q("team")),
        )
        // A person's own machines are as many as the list of people says.
        const own = w.users.find((u) => u.id === q("account"))
        return paged(own ? rows.slice(0, own.machines) : rows, url, (m) => m.id)
      }
      const found = w.machines.find((m) => m.id === id)
      return found
        ? ({
            ...found,
            enrolled_at: found.created_at,
            host_service_version: found.version,
            connector_state: "connected",
            update_health: "ok",
            observed_capabilities: ["terminal_host", "file_transfer"],
            installation_generation: 1,
          } satisfies S["OperatorMachineRecord"])
        : missing
    }
    case "tunnels":
      return paged(w.tunnels, url, (t) => t.id)
    case "abuse-reports":
      return paged(
        w.reports.filter(
          (r) =>
            matches(q("hostname"), r.hostname) &&
            (!q("status") || r.status === q("status")) &&
            (!q("reason") || r.reason === q("reason")),
        ),
        url,
        (r) => r.id,
      )
    case "blocks":
      return paged(
        w.blocks.filter((b) => matches(q("q"), b.value) && b.running === (q("state") !== "ended")),
        url,
        (b) => b.id,
      )
    case "infrastructure":
      return {
        observed_at: ago(0),
        today: ago(0).slice(0, 10),
        month_start: ago(0).slice(0, 8) + "01",
        total: w.nodes.length,
        summary: { edges: 0, relays: 0, servers: 0, attention: 1, throttled_workspaces: 3 },
        thresholds: {
          monthly_traffic_bytes: 20e12,
          traffic_warn_fraction: 0.8,
          edge_cpu_warn_percent: 50,
          relay_rss_warn_bytes: 2 ** 30,
          cpu_sustained_seconds: 300,
        },
        items: w.nodes.map((n) => ({
          id: n.id,
          kind: n.roles.includes("relay") ? "relay" : "edge",
          cpu_percent: 9,
          cpu_sustained_percent: n.id === "edge_2" ? 63 : 8,
          rss_bytes: 214e6,
          connections: n.carriers,
          bytes_today: 4.1e9,
          bytes_month: n.id === "relay_2" ? 21.4e12 : n.bytes_month,
          warnings:
            n.id === "edge_2"
              ? [{ code: "edge_cpu_high", severity: "warning", message: "Sustained CPU is 63% (warning at 50%)." }]
              : n.id === "relay_2"
                ? [
                    {
                      code: "traffic_allowance_exceeded",
                      severity: "critical",
                      message: "This month's traffic 21.4 TB is past the 20.0 TB allowance.",
                    },
                  ]
                : n.id === "edge_3"
                  ? [{ code: "heartbeat_stale", severity: "critical", message: "No heartbeat for 12 minutes." }]
                  : [],
        })),
      } satisfies S["OperatorCapacityPage"]
    case "regions":
      return paged(w.regions, url, (r) => r.id)
    case "nodes":
      return paged(
        w.nodes.filter((n) => !q("region") || n.region_id === q("region")),
        url,
        (n) => n.id,
      )
    case "private-domains":
      return { items: w.privateDomains }
    case "server-nodes":
      return paged(w.mainServers, url, (n) => n.id)
    case "problems":
      return { checked_at: ago(30_000), mail: true, open: [], fixed: [] }
    case "main-servers": {
      const part = (machine_id: string, name: string, kind: "database" | "console"): S["MainServer"] => ({
        machine_id,
        name,
        parts: [kind],
        version: versions[0],
        address: "203.0.113.20",
        last_report_at: ago(4000),
        silent: false,
        disks: [],
        certificates: [],
        problems: 0,
        open_problems: [],
      })
      return {
        machines: w.size === "none" ? [] : [part("m_db", "db-1", "database"), part("m_web", "web-1", "console")],
        elsewhere: [],
      } satisfies S["MainServers"]
    }
    case "selfhost":
      if (id === "ports") return portRules(true, true, []).map(({ state: _, ...rule }) => rule)
      if (id === "joins") return w.join ?? refuse(404, "join_not_found", "Join not found.")
      return { items: w.servers, total: w.servers.length, pagination: { total: w.servers.length, next_offset: null } }
    case "fleet": {
      const rows = versionsRows(w)
      const machines = rows.reduce((n, r) => n + r.machines, 0)
      if (id === "versions")
        return {
          observed_at: ago(9000),
          machines,
          online: Math.round(machines * 0.7),
          users: 900,
          teams: 34,
          platforms: [],
          versions: rows,
          failures: [],
          non_official: { machines: 4, online: 2, versions: 1 },
        } satisfies S["OperatorFleetVersions"]
      return {
        observed_at: ago(9000),
        rollouts:
          w.size === "none"
            ? []
            : [
                {
                  version: versions[0],
                  platforms: ["darwin", "linux", "windows"],
                  started_at: ago(3 * day),
                  updated: 1077,
                  older: 268,
                  other: 4,
                  failed: 1,
                  rolled_back: 1,
                  offline_since_start: 60,
                  offline_now: 41,
                  failures: [],
                  series: days(4, (i) => [120, 540, 900, 1077][i]).map((d) => ({
                    day: d.day,
                    total: 1345,
                    updated: d.n,
                    failed: 2,
                  })),
                },
              ],
      } satisfies S["OperatorFleetRollouts"]
    }
    case "client-update-policy":
      return {
        schema: "paperboat.client-update-policy/v1",
        revision: 2,
        minimum_version: "",
        reason: "",
        ...(w.size !== "none" && { latest_version: "2026.12.20.1" }),
        ...w.floors[q("component") ?? "pb"],
      } satisfies S["AdminClientUpdatePolicy"]
    case "announcements":
      return paged(w.announcements, url, (a) => a.id)
    case "notices":
      return paged(w.mails, url, (m) => m.id ?? "")
    case "analytics": {
      const n = Number(q("days") ?? 30)
      const scale = w.size === "none" ? 0 : 1
      const pair = (value: number, previous: number) => ({ value: value * scale, previous: previous * scale })
      const wave = (i: number, base: number) => scale * (base + base * 0.35 * Math.sin(i / 1.6) + i)
      if (id === "site")
        return {
          observed_at: ago(3 * minute),
          days: n,
          url: "https://posthog.example.test/project/1",
          online: 7 * scale,
          visitors: pair(12840, 11020),
          signups: pair(412, 431),
          daily: days(n, (i) => wave(i, 400)).map((d, i) => ({
            day: d.day,
            visitors: d.n,
            signups: Math.round(wave(i, 12)),
          })),
          referrers: scale
            ? [
                { name: "news.ycombinator.com", visitors: 4100, signup_clicks: 210 },
                { name: "$direct", visitors: 3900, signup_clicks: 160 },
                { name: "github.com", visitors: 1800, signup_clicks: 95 },
                { name: "www.reddit.com", visitors: 640, signup_clicks: 12 },
              ]
            : [],
          campaigns: scale ? [{ name: "launch-week", visitors: 940, signup_clicks: 71 }] : [],
          pages: scale
            ? [
                { name: "/", count: 9800 },
                { name: "/pricing", count: 3100 },
                { name: "/docs/tunnels", count: 1400 },
                { name: "/security", count: 610 },
              ]
            : [],
          countries: scale
            ? [
                { name: "US", count: 4200 },
                { name: "DE", count: 1900 },
                { name: "IN", count: 1750 },
                { name: "FR", count: 640 },
              ]
            : [],
        } satisfies S["OperatorAnalyticsSite"]
      return {
        observed_at: ago(3 * minute),
        days: n,
        ...(scale && !session.includes("selfhost") && { url: "https://posthog.example.test/project/1" }),
        online: 31 * scale,
        daily_active: pair(318, 301),
        weekly_active: pair(1204, 1090),
        paid: pair(38, 29),
        active_accounts: 2110 * scale,
        funnel: scale
          ? [
              { step: "Signed up", count: 412 },
              { step: "Added a machine", count: 297 },
              { step: "Used a terminal", count: 251 },
            ]
          : [],
        retention: {
          size: 390 * scale,
          retained: 164 * scale,
          previous_size: 402 * scale,
          previous_retained: 149 * scale,
        },
        adoption: scale
          ? [
              { name: "terminal", count: 1630 },
              { name: "tunnel", count: 1210 },
              { name: "ssh", count: 700 },
              { name: "transfer", count: 420 },
              { name: "env", count: 190 },
            ]
          : [],
        daily: days(n, (i) => wave(i, 300)).map((d, i) => ({
          day: d.day,
          active: d.n,
          paid: scale * (i % 4 === 1 ? 3 : 1),
        })),
        weekly: scale ? days(Math.ceil(n / 7), (i) => 1000 + i * 50).map((d) => ({ name: d.day, count: d.n })) : [],
      } satisfies S["OperatorAnalyticsConsole"]
    }
    case "audit":
      return paged(
        w.events.filter(
          (e) =>
            matches(q("about"), e.target.name ?? "", e.target.id, e.action, e.request_id ?? "") &&
            matches(q("actor"), e.actor.email ?? "") &&
            (!q("result") || e.result === q("result")) &&
            (!q("action") ||
              q("action")!
                .split(",")
                .some((a) => e.action.startsWith(a))),
        ),
        url,
        (e) => e.id,
      )
    case "settings":
      return { on: false } satisfies S["MailServer"]
    case "operators":
      if (sub === "sessions")
        return paged(
          [
            {
              id: "a".repeat(64),
              created_at: ago(3 * hour),
              expires_at: new Date(Date.now() + 5 * hour).toISOString(),
              mfa_pending: false,
            },
            {
              id: "b".repeat(64),
              created_at: ago(6 * hour),
              expires_at: new Date(Date.now() + 2 * hour).toISOString(),
              mfa_pending: false,
            },
          ] satisfies S["OperatorSession"][],
          url,
          (s) => s.id,
        )
      return paged(w.operators, url, (o) => o.id)
    case "plans": {
      const now = w.plans.find((x) => x.plan === id)?.limits
      if (sub !== "above" || !now) return { plans: w.plans }
      const over = (name: "machines" | "publications" | "browser_terminals" | "raw_tunnels", n: number) =>
        Number(q(name)) < now[name] ? n : 0
      return {
        traffic: Number(q("traffic_bytes")) < now.traffic_bytes ? 214 : 0,
        machines: over("machines", 1),
        publications: over("publications", 36),
        browser_terminals: over("browser_terminals", 3),
        raw_tunnels: over("raw_tunnels", 12),
      }
    }
    case "billing": {
      if (id === "products") return paged(w.products, url, (x) => x.code)
      if (id === "workspace-operations") {
        const all: S["OperatorBillingOperation"][] = w.stuck
          ? [
              {
                id: "op_1",
                workspace_id: "personal:usr_1001",
                kind: "checkout",
                state: "uncertain",
                provider_attempted_at: ago(2 * hour),
                created_at: ago(2 * hour),
                updated_at: ago(hour),
              },
            ]
          : []
        return paged(
          all.filter((o) => !q("workspace") || o.workspace_id === q("workspace")),
          url,
          (o) => o.id,
        )
      }
      return {
        workspace_id: sub,
        bandwidth: {
          plan_bytes: 1e11,
          granted_bytes: 1e11,
          usage_bytes: 7.4e10,
          throttled: false,
          throttle_lifted: false,
          resets_at: new Date(Date.now() + 18 * day).toISOString(),
        },
        limits: [
          {
            kind: "machines",
            used: w.users.find((u) => sub === `personal:${u.id}`)?.machines ?? 22,
            plan: 25,
            limit: 25,
          },
          { kind: "publications", used: 6, plan: 5, override: 20, limit: 20 },
          { kind: "browser_terminals", used: 1, plan: 5, limit: 5 },
        ],
        grants: [
          {
            id: "gr_1",
            workspace_id: sub,
            kind: "publications",
            amount: 20,
            reason: "Runs a workshop in January",
            created_by: "Ravi Menon",
            created_at: ago(5 * day),
            ends_at: new Date(Date.now() + 40 * day).toISOString(),
            running: true,
          },
        ],
      } satisfies S["OperatorEntitlements"]
    }
    case "overview": {
      const role = operators[session.split("-")[0]].role
      const failed = (rows: { billing_state: string }[]) =>
        rows.filter((r) => r.billing_state === "past_due" || r.billing_state === "unpaid").length
      const has = w.size !== "none"
      return {
        observed_at: ago(5000),
        machines: {
          total: w.machines.length,
          online: w.machines.filter((m) => m.ready).length,
          new_week: w.machines.filter((m) => m.created_at > ago(7 * day)).length,
        },
        ...(allowed(role, "support") && {
          users: {
            total: w.users.length,
            new_week: w.users.filter((u) => u.created_at > ago(7 * day)).length,
            unpaid: failed(w.users),
          },
          teams: {
            total: w.teams.length,
            new_week: w.teams.filter((t) => t.created_at > ago(7 * day)).length,
            unpaid: failed(w.teams),
          },
        }),
        ...(allowed(role, "operations") && {
          traffic_month: {
            direct_bytes: has ? 4.2e12 : 0,
            relay_bytes: has ? Math.round(w.regions.reduce((sum, r) => sum + (r.bytes_month ?? 0), 0) * 0.35) : 0,
            edge_bytes: has ? Math.round(w.regions.reduce((sum, r) => sum + (r.bytes_month ?? 0), 0) * 0.65) : 0,
          },
          ...(has && { release: { version: versions[0], machines: 1349, updated: 1077 } }),
        }),
      } satisfies S["OperatorOverview"]
    }
    case "sentry": {
      const down = refuse(
        503,
        "operator_evidence_unavailable",
        "The error tracker did not answer. Try again in a minute.",
      )
      if (id === "events") return sub === downEvent ? down : trackerDetail("9100")
      if (sub) {
        const issue = p.split("/")[3]
        return issue === "9199" ? down : trackerDetail(issue)
      }
      if (id === "logs") {
        const q = url.searchParams
        const lines = Array.from({ length: w.size === "none" ? 0 : 6 }, (_, i): S["LogLine"] => ({
          id: `019b0000-0000-7000-8000-00000000000${i}`,
          project: pick(["server", "edge", "console"], i),
          at: ago(i * 7 * 60_000 + 30_000),
          level: pick(["warn", "info", "error"], i),
          text: pick(["http_end", "draining edge connection", "console api failure"], i),
          fields: pick<Record<string, string>>(
            [{ status: "503", route: "GET /v1/machines" }, { reason: "shutdown" }, { status: "502", method: "GET" }],
            i,
          ),
          support_reference: i === 0 ? reference("err") : undefined,
          url: `https://errors.example.test/org/logs?query=${i}`,
        }))
        return paged(
          lines.filter(
            (l) =>
              (!q.get("part") || l.project === q.get("part")) &&
              (!q.get("level") || l.level === "error" || l.level === q.get("level")) &&
              (!q.get("q") || `${l.text} ${l.support_reference}`.includes(q.get("q") ?? "")),
          ),
          url,
          (x) => x.id,
        )
      }
      if (id === "slow-requests")
        return paged(
          Array.from({ length: w.size === "none" ? 0 : 4 }, (_, i): S["SlowRequest"] => ({
            project: pick(["server", "console", "admin"], i),
            name: pick(["GET /v1/machines", "/machines/[id]", "/overview", "worker_operational_health"], i),
            url: `https://errors.example.test/org/performance/transaction-groups/${i + 1}`,
            typical_ms: [1840.4, 610, 320.2, 90][i],
            slow_ms: [9200, 2400, 870.6, 410][i],
            count: [48, 1204, 31, 7][i],
            last_seen: ago(i * 2 * hour + 4 * minute),
          })),
          url,
          (x) => x.url,
        )
      return paged(
        Array.from({ length: w.size === "none" ? 0 : 7 }, (_, i): S["SentryIssue"] => ({
          project: pick(["paperboat-server", "paperboat-native", "paperboat-console"], i),
          id: String(9100 + i),
          short_id: pick(["PAPERBOAT-SERVER", "PAPERBOAT-NATIVE", "PAPERBOAT-CONSOLE"], i) + `-${41 + i}`,
          title: pick(
            [
              "internal_error: network_timeout",
              "paperboat error log: transfer.go:88 in Sender.flush: broken_pipe (net.OpError)",
              "TypeError: undefined is not an object (evaluating 'machine.alias')",
              "",
            ],
            i,
          ),
          url: `https://errors.example.test/org/issues/${9100 + i}`,
          level: pick(["error", "warning", "fatal"], i),
          status: i === 4 ? "resolved" : "unresolved",
          count: [214, 31, 2, 9, 77, 1, 5][i],
          first_seen: ago((i + 1) * 2 * day),
          last_seen: ago(i * 3 * hour + 4 * minute),
        })),
        url,
        (x) => x.id,
      )
    }
    case "bug-reports": {
      const sent: S["OperatorBugReport"][] = (w.size === "none" ? [] : [0, 1, 2]).map((i) => ({
        support_reference: i ? reference(`bug${i}`) : reference("bundle"),
        owner: person(i),
        app: i === 1,
        computer: ["mira-macbook", "Jonas’s phone", "build-box"][i],
        sent_at: ago(2 * hour + i * day),
        bytes: 184_320 * (i + 1),
      }))
      return paged(
        sent.filter((r) => !q("account") || r.owner.id === q("account")),
        url,
        (r) => r.support_reference,
      )
    }
    case "support": {
      const kinds = [
        ["terminal", "open", "machine_unreachable"],
        ["paperboat-server", "http_tunnels", "region_unavailable"],
        ["paperboat-server", "http_files", "storage_unavailable"],
        ["cli", "install", "download_failed"],
      ]
      const shown = [
        ...Array.from(
          { length: w.size === "none" ? 0 : w.size === "one" ? 1 : 9 },
          (_, i): S["OperatorSupportReference"] & { request: string } => {
            const [component, operation, code] = pick(kinds, i)
            return {
              support_reference: i ? reference(`err${i}`) : reference("err"),
              owner: i % 5 === 3 ? { id: "", name: "", email: "" } : person(i % 3),
              last_seen: ago(20 * minute + i * 47 * minute),
              reports: i ? 1 : 3,
              component,
              operation,
              code,
              release: pick(versions, i),
              request: `request_${reference(`req${i % 7}`).slice(8)}`,
            }
          },
        ),
        ...(w.size === "none" || w.size === "one"
          ? []
          : Array.from({ length: 18 }, (_, k): S["OperatorSupportReference"] & { request: string } => {
              const [component, operation, code] = kinds[0]
              return {
                support_reference: reference(`rel${k}`),
                owner: person(k % 2),
                last_seen: ago(20 * minute + (9 + k) * 47 * minute),
                reports: 1,
                component,
                operation,
                code,
                release: pick(versions, k),
                request: `request_${reference(`rel${k}`).slice(8)}`,
              }
            })),
      ]
      if (!id) {
        if (!q("account") && !q("q") && !q("related")) {
          const grouped = new Map<string, { row: S["OperatorSupportReference"]; owners: Set<string> }>()
          for (const r of shown) {
            const key = `${r.component}/${r.operation}/${r.code}`
            const existing = grouped.get(key)
            if (!existing) {
              grouped.set(key, {
                row: {
                  support_reference: r.support_reference,
                  owner: r.owner,
                  last_seen: r.last_seen,
                  reports: r.reports,
                  component: r.component,
                  operation: r.operation,
                  code: r.code,
                  release: r.release,
                },
                owners: new Set(r.owner.id ? [r.owner.id] : []),
              })
            } else {
              existing.row.reports += r.reports
              if (r.owner.id) {
                existing.owners.add(r.owner.id)
                if (!existing.row.owner.id) existing.row.owner = r.owner
              }
            }
          }
          const rows = [...grouped.values()].map(({ row, owners }) => ({
            ...row,
            people: owners.size,
            owner: owners.size === 1 ? row.owner : { id: "", name: "", email: "" },
          }))
          return paged(rows, url, (r) => r.support_reference)
        }
        const base = q("related") ? shown.find((x) => x.support_reference === q("related")) : undefined
        const rows = shown.filter(
          (r) =>
            (!q("account") || r.owner.id === q("account")) &&
            (!q("q") || r.support_reference === q("q") || r.request === q("q")) &&
            (!q("related") ||
              (base &&
                r.support_reference !== q("related") &&
                (r.request === base.request ||
                  (r.component === base.component && r.operation === base.operation && r.code === base.code)))),
        )
        return paged(
          rows.map((r) => ({ ...r, request: undefined })),
          url,
          (r) => r.support_reference,
        )
      }
      if (sub === "bundle") return { url: new URL("/files/bundle.zip", url).href }
      if (id === reference("bundle") || id === reference("unfinished"))
        return {
          support_reference: id,
          owner_id: "usr_1001",
          status: "available",
          diagnostic_bundle: {
            state: id === reference("bundle") ? "uploaded" : "unfinished",
            sent_at: ago(2 * hour),
            bytes: 184_320,
            kept_until: new Date(Date.now() + 14 * day - 2 * hour).toISOString(),
          },
          records_by_owner: {},
          truncated: false,
          sentry_links: {},
          sentry_search_url: "",
          dropped_records: 0,
          message: "",
        } satisfies S["SupportLookupResponse"]["data"]
      const event = id === reference("down") ? downEvent : "9f2c4e7ab1d04c55a8e3b1c2d4f5a6b7"
      return {
        support_reference: id,
        owner_id: "usr_1000",
        status: "available",
        records_by_owner: {
          usr_1000: [
            {
              id: "rec_1",
              owner_id: "usr_1000",
              component: "terminal",
              operation: "open",
              stage: "connect",
              code: "machine_unreachable",
              cause: "network_timeout",
              error_type: "net.OpError",
              error_chain: ["open terminal", "dial machine over relay", "net.OpError: i/o timeout"],
              source_file: "gateway.go",
              source_line: 214,
              source_function: "Gateway.Open",
              request_id: `request_${reference("req0").slice(8)}`,
              correlation_id: "operation_7f3a",
              http_status: 504,
              sentry_event_id: event,
              outcome: "failed",
              severity: "error",
              release: "2026.12.20.1",
              support_reference: id,
              at: ago(20 * minute),
              expires_at: new Date(Date.now() + 6 * day).toISOString(),
              reporting: "unconfirmed",
              group_first_seen: ago(26 * hour),
              group_last_seen: ago(20 * minute),
              group_occurrences: 3,
            },
          ],
        },
        truncated: false,
        diagnostic_bundle: null,
        sentry_links: { [event]: `https://errors.example.test/issues/?query=${event}` },
        sentry_search_url: "https://errors.example.test",
        dropped_records: 0,
        message: "",
      } satisfies S["SupportLookupResponse"]["data"]
    }
    case "status":
      return {
        observed_at: ago(3000),
        build: { version: versions[0], commit: "4f1c2ab" },
        readiness: "ready",
        dimensions: {
          release_metadata: w.stuck
            ? {
                status: "degraded",
                code: "release_metadata_expiring_timestamp",
                since: new Date(Date.now() + 9 * hour).toISOString(),
              }
            : { status: "healthy" },
        },
        configuration: { mail_mode: "normal" },
      } satisfies S["OperatorStatus"]
    case "transactional-mails":
      return paged(
        w.stuck ? [{ id: "mail_1", attempts: 5, first_attempt_at: ago(5 * hour), created_at: ago(5 * hour) }] : [],
        url,
        (m) => m.id,
      )
    case "control-operations":
      return paged(
        w.stuck
          ? [
              {
                id: "ctl_1",
                type: "machine_cleanup",
                state: "dead_letter",
                attempts: 12,
                created_at: ago(8 * hour),
                updated_at: ago(hour),
              },
            ]
          : [],
        url,
        (o) => o.id,
      )
    case "mint":
      return {
        items: [
          { key_id: "2026-12", active: true, withdrawn: false },
          { key_id: "2026-06", active: false, withdrawn: false },
          { key_id: "2026-01", active: false, withdrawn: true, revoked_at: ago(100 * day), reason: "Leaked in a log" },
        ],
        total: 3,
      } satisfies S["OperatorSigningKeyPage"]
    case "maintenance":
      return w.maintenance
    case "breakglass":
      if (id === "preview") return preview(w.emergency.ready, w.emergency.own)
      return w.emergency.run ?? missing
    case "search": {
      const typed = q("q")
      const results: S["OperatorFound"][] = [
        ...w.users
          .filter((u) => matches(typed, u.primary_email, u.display_name))
          .slice(0, 4)
          .map((u) => ({
            kind: "user" as const,
            id: u.id,
            title: u.display_name || u.primary_email,
            detail: u.primary_email,
          })),
        ...w.machines
          .filter((m) => matches(typed, m.alias))
          .slice(0, 4)
          .map((m) => ({ kind: "machine" as const, id: m.id, title: m.alias, detail: m.owner.email })),
        ...w.tunnels
          .filter((t) => matches(typed, t.address))
          .slice(0, 4)
          .map((t) => ({
            kind: "tunnel" as const,
            id: t.id,
            title: t.address,
            detail: t.machine_name,
            machine_id: t.machine_id,
          })),
      ]
      if (typed === reference("err") || typed === `request_${reference("req0").slice(8)}`)
        results.push({ kind: "support_reference", id: reference("err"), title: reference("err"), detail: mail(0) })
      return { results } satisfies S["OperatorSearchResult"]
    }
  }
  return missing
}

export type Write = { method: string; path: string; target: string; reason: string; body: Record<string, unknown> }

/** The join line, and what changes a node for everyone (/v1/admin/selfhost/joins, …/servers/{id}[/update|/port-check]). */
function writeSelfhost(
  w: World,
  method: string,
  part: string,
  serverId: string,
  verb: string | undefined,
  body: Record<string, unknown>,
): unknown {
  if (part === "joins") {
    w.joining = body as World["joining"]
    w.join = { join_id: "join1", expires_at: new Date(Date.now() + hour).toISOString() }
    return {
      ...w.join,
      command:
        "curl -fsSL https://get.example.test/selfhost | PAPERBOAT_JOIN=pbj_0123456789abcdefghijklmnopqrstuvwxyzABCDEF sh -s -- --api https://api.example.test",
    }
  }
  const server = w.servers.find((x) => x.server_id === serverId)
  if (!server) return refuse(404, "server_not_found", "Server not found.")
  const own = w.nodes.filter((n) => server.node_ids?.includes(n.id))
  if (method === "DELETE") {
    w.servers = w.servers.filter((x) => x !== server)
    w.nodes = w.nodes.filter((n) => !own.includes(n))
    return {}
  }
  if (verb === "update")
    return Object.assign(server, {
      update: { id: "u1", target_version: "2026.12.20.1", state: "downloading", updated_at: ago(0) },
    })
  if (verb === "port-check") {
    server.ports = { ...server.ports, checking: true }
    setTimeout(
      () =>
        (server.ports = { rules: portRules(server.tunnels.on, server.relay.on), checked_at: ago(0), checking: false }),
      2000,
    )
    return server
  }
  const served = w.servers.some((x) => x !== server && x.region === server.region && x.tunnels.on && x.tunnels.ready)
  if (body.tunnels === false && !served)
    return refuse(
      409,
      "last_serving_edge",
      "This is the last node that serves tunnels in a region that is turned on. Add another node there first, or turn the region off.",
    )
  for (const role of ["tunnels", "relay"] as const) {
    if (!(role in body)) continue
    const on = Boolean(body[role])
    server[role] = { on, ready: on }
    for (const n of own)
      if (n.roles.includes(role === "relay" ? "relay" : "edge"))
        Object.assign(n, { state: on ? "active" : "draining", drained: !on, ready: on, carriers: on ? n.carriers : 0 })
  }
  if (body.id) server.id = String(body.id)
  if (body.name) server.name = String(body.name)
  server.ports = { ...server.ports, rules: portRules(server.tunnels.on, server.relay.on) }
  return server
}

/** A private access domain: added, and working once `ready`. */
const privateDomain = (hostname: string, ready: boolean): S["WorkspaceDomain"] => {
  const record_status = ready ? "verified" : "missing"
  return {
    id: `wsd_${hostname}`,
    hostname,
    workspace: "",
    purpose: "private",
    state: ready ? "verified" : "pending_dns",
    records: [
      {
        name: `_paperboat.${hostname}`,
        type: "CNAME",
        value: "3f9a1c.challenges.example.test",
        purpose: "verification",
        required: true,
        record_status,
        observed_values: [],
      },
      {
        name: `*.${hostname}`,
        type: "A",
        value: "127.100.0.1",
        purpose: "private_access",
        required: true,
        record_status,
        observed_values: [],
      },
    ],
    observed_records: [],
    dns_health: ready ? "healthy" : "missing",
    last_checked_at: ago(minute),
    next_check_at: ago(-minute),
    certificate: { state: "not_applicable" },
    used_by: [],
    used_by_others: 0,
    created_at: ago(hour),
  }
}

/** What a write answers, and its effect on what is read next. */
function write(w: World, { method, path, body, reason }: Write): unknown {
  const [area, id, action, last] = path.replace("/v1/admin/", "").split("/").map(decodeURIComponent)
  const change = <T extends object>(item: T | undefined, next: Partial<T>) =>
    item ? Object.assign(item, next) : undefined
  if (area === "accounts" && action === "ban")
    change(
      w.users.find((u) => u.id === id),
      { status: "suspended", ban_reason: reason, banned_at: ago(0) },
    )
  if (area === "accounts" && action === "unban")
    change(
      w.users.find((u) => u.id === id),
      { status: "active", ban_reason: undefined, banned_at: undefined },
    )
  if (area === "private-domains") {
    // Adding one waits for DNS; "Check now" finds the records.
    if (!id) w.privateDomains.push(privateDomain(String(body.hostname), false))
    if (method === "DELETE") w.privateDomains = w.privateDomains.filter((d) => d.id !== id)
    if (action === "default")
      w.privateDomains = w.privateDomains.map((d) => ({ ...d, default: d.id === id || undefined }))
    if (action === "check")
      w.privateDomains = w.privateDomains.map((d) =>
        d.id === id ? { ...privateDomain(d.hostname, true), default: d.default } : d,
      )
    return id ? {} : w.privateDomains.at(-1)
  }
  if (area === "abuse-reports")
    change(
      w.reports.find((r) => r.id === id),
      { status: body.status as "open" },
    )
  if (area === "publications") {
    if (action === "block") {
      w.blocks.unshift({ ...block(0), id: `blk_${id}`, value: id, reason, created_at: ago(0) })
      change(
        w.reports.find((r) => r.id === body.report_id),
        { status: "actioned" },
      )
    } else
      change(
        w.blocks.find((b) => b.value === id),
        { running: false },
      )
  }
  if (area === "ip-blocks" && !id)
    w.blocks.unshift({
      ...block(1),
      id: `blk_${String(body.cidr)}`,
      value: String(body.cidr),
      reason,
      created_at: ago(0),
    })
  if (area === "ip-blocks" && id)
    change(
      w.blocks.find((b) => b.id === id),
      { running: false },
    )
  if (area === "regions" && action === "create")
    w.regions.push(
      region(id, String(body.display_name), { servers: 0, machines: 0, bytes_month: 0, load_percent: undefined }),
    )
  if (area === "regions" && action === "update")
    change(
      w.regions.find((r) => r.id === id),
      { display_name: String(body.display_name) },
    )
  if (area === "regions" && (action === "enable" || action === "disable"))
    change(
      w.regions.find((r) => r.id === id),
      { enabled: action === "enable" },
    )
  if (area === "nodes" && action === "drain-move")
    change(
      w.nodes.find((n) => n.id === id),
      { state: "draining", drained: true, carriers: 0 },
    )
  if (area === "nodes" && action === "resume")
    change(
      w.nodes.find((n) => n.id === id),
      { state: "active" },
    )
  if (area === "nodes" && action === "retire") w.nodes = w.nodes.filter((n) => n.id !== id)
  if (area === "selfhost") return writeSelfhost(w, method, id, action, last, body)
  // One at a time, as a server with many does; the second request has to name the first one's moment.
  if (area === "users" && (id === "approve-waiting" || id === "decline-waiting")) {
    const waits = w.users.filter((u) => u.status === "waiting")
    w.users = w.users.flatMap((u) =>
      u !== waits[0] ? u : id === "approve-waiting" ? { ...u, status: "active" as const } : [],
    )
    return { waiting: waits.length - 1, before: body.before ?? "2026-12-31T10:00:00.123456Z" }
  }
  if (area === "users" && id === "invitations" && method === "DELETE") {
    w.invitations = w.invitations.filter((i) => i.id !== action)
    return {}
  }
  // The ID of an invitation to the server only names its link, so a new link changes it.
  if (area === "users" && id === "invitations")
    w.invitations = w.invitations.map((i) =>
      i.email === body.email && !i.team_id && !body.team_id ? { ...i, id: `${i.id}_new` } : i,
    )
  if (area === "users" && id === "invitations")
    return { url: `https://app.boat.example.test/link#token=${"k4Qd92mfXq7ph3ta".repeat(2)}` }
  if (area === "client-update-policy") return body
  if (area === "announcements" && !id)
    w.announcements.unshift({
      ...(body as unknown as S["OperatorAnnouncement"]),
      id: "ann_new",
      state: "live",
      starts_at: ago(0),
      created_by: "root@example.test",
      created_at: ago(0),
      updated_at: ago(0),
      reads: 0,
      dismissals: 0,
    })
  if (area === "announcements" && action === "retract")
    change(
      w.announcements.find((a) => a.id === id),
      { state: "retracted" },
    )
  if (area === "notices") {
    const sent: S["OperatorNotice"] = {
      id: "ntc_new",
      kind: String(body.kind),
      audience_kind: String(body.audience_kind),
      subject: "Paperboat costs more from 1 March",
      html: "<p>Hello,</p><p>Pro costs $9 a month from 1 March.</p>",
      recipients: 412,
      created_at: ago(0),
    }
    if (!body.dry_run) w.mails.unshift(sent)
    return sent
  }
  if (area === "operators" && !id) {
    if (!w.operators.some((o) => o.email === body.email))
      w.operators.push({
        id: "operator_invited",
        email: String(body.email),
        name: "",
        role: body.role as Role,
        status: "active",
        mfa_enrolled: false,
        invited: true,
        live_sessions: 0,
        created_at: ago(0),
      })
    return {
      resource_id: "operator_invited",
      state: "invited",
      version: 1,
      setup_token: "invite-FIXTURE-token",
    } satisfies S["OperatorActionResult"]
  }
  if (area === "operators" && (action === "disable" || action === "enable"))
    change(
      w.operators.find((o) => o.id === id),
      { status: action === "disable" ? "disabled" : "active", ...(action === "disable" && { live_sessions: 0 }) },
    )
  if (area === "breakglass" && id === "keys") w.emergency.ready = true
  if (area === "breakglass" && id === "runs") w.emergency.run = action ? undefined : emergencyRun("pickup")
  if (area === "plans") {
    const plan = w.plans.find((x) => x.plan === id)
    if (plan) return Object.assign(plan, body, { revision: plan.revision + 1 })
  }
  if (area === "maintenance") {
    const { on, text, expected_end } = body as S["MaintenanceInput"]
    const byFile = w.maintenance.servers_on_by_file
    w.maintenance = {
      on,
      text: on ? (text ?? "") : "",
      expected_end: on ? expected_end : undefined,
      ...(on && { since: w.maintenance.since ?? ago(0), by: w.maintenance.by ?? "root@example.test" }),
      servers: 3,
      servers_on: on ? 3 : byFile.length,
      servers_on_by_file: byFile,
    }
    return w.maintenance
  }
  return { resource_id: id ?? "", state: "ok", version: 5 }
}

// The server's own rules (which role, where a write's target comes from, whether it asks why), read from its source, so
// the fixture refuses what the real guard refuses.
const policies = [
  ...readFileSync(new URL("../../server/internal/httpapi/operator_handlers.go", import.meta.url), "utf8").matchAll(
    /^\s*"(GET|POST|PUT|PATCH|DELETE) (\/v1\/[^"]+)":\s*\{"(\w+)", "([^"]*)", "([^"]*)", "[^"]*", (true|false)\}/gm,
  ),
].map((m) => ({
  method: m[1],
  path: new RegExp(`^${m[2].replaceAll(/\{(\w+)\}/g, "(?<$1>[^/]+)")}$`),
  may: m[3],
  parameter: m[4],
  target: m[5],
  reason: m[6] === "true",
}))
if (policies.length < 80) throw new Error(`read only ${policies.length} rules from the server's source`)
const allowed = (role: Role, may: string) =>
  role === "admin" || role === may || (may === "support" && role === "billing") || may === "machines" || may === "self"

const operators: Record<string, { email: string; name: string; role: Role }> = {
  admin: { email: "root@example.test", name: "Ravi Menon", role: "admin" },
  support: { email: "support@example.test", name: "Leila Haddad", role: "support" },
  billing: { email: "billing@example.test", name: "Owen Price", role: "billing" },
  operations: { email: "ops@example.test", name: "Clara Jensen", role: "operations" },
}

/** The fixture on a port; `world(session)` is what that session sees and `writes` what the panel changed. */
export function startFixture(port: number) {
  const worlds = new Map<string, World>()
  const world = (session: string) => {
    const known = worlds.get(session)
    if (known) return known
    const made = session.endsWith("-selfhost")
      ? ownServer(worldOf("many"))
      : worldOf(session.endsWith("-none") ? "none" : session.endsWith("-one") ? "one" : "many")
    worlds.set(session, made)
    return made
  }
  const writes: Write[] = []
  /** Paths that answer 503 until they are taken out again. */
  const failing = new Set<string>()
  const pending = new Map<string, "enroll" | "verify">()

  const server = http.createServer((req, res) => {
    const url = new URL(req.url ?? "/", `http://127.0.0.1:${port}`)
    const send = (status: number, body: unknown, headers: Record<string, string> = {}) => {
      res.writeHead(status, { "content-type": "application/json", ...headers })
      res.end(status === 204 ? undefined : JSON.stringify(body))
    }
    const answer = (out: unknown) => {
      const failed = out as Partial<Answer>
      if (failed.code && typeof failed.status === "number" && failed.message)
        return send(failed.status, {
          error: { code: failed.code, message: failed.message, support_reference: reference(url.pathname) },
        })
      send(200, { data: out })
    }
    // The file storage: a link of its own, without a session.
    if (url.pathname === "/files/bundle.zip") {
      res.writeHead(200, {
        "content-type": "application/zip",
        "content-disposition": 'attachment; filename="paperboat-bundle.zip"',
      })
      return res.end("bundle")
    }
    const session = /pb-operator-session=([^;]+)/.exec(req.headers.cookie ?? "")?.[1] ?? ""
    const me = operators[session.split("-")[0]]
    let raw = ""
    req.on("data", (chunk) => (raw += chunk))
    req.on("end", () => {
      const body = (raw ? JSON.parse(raw) : {}) as Record<string, unknown>
      // The status service, which the panel's own server asks; it knows no session, so it is the first world's.
      if (url.pathname.startsWith("/api/admin/")) {
        const w = world("admin")
        const action = url.pathname.replace("/api/admin/", "")
        if (action === "problems")
          return send(200, {
            now: Date.now(),
            at: Date.now() - 20_000,
            open: w.problems,
            fixed: w.fixed,
            watched:
              w.problems.length > 0
                ? watched
                : watched.map((x) => ({
                    ...x,
                    note: "All fine",
                    open: 0,
                    rows: x.rows.map((r) => ({ ...r, note: "", ok: true })),
                  })),
          })
        if (action === "state")
          return send(200, {
            public: { components: statusParts, incidents: w.incidents, maintenance: [] },
            admin: { subscribers: 320 },
          })
        if (action === "incidents") {
          w.incidents.unshift({
            id: "inc_1",
            title: String(body.title),
            status: String(body.status),
            impact: String(body.impact),
            components: body.components as string[],
            created: Date.now(),
            updates: [{ status: String(body.status), body: String(body.body), ts: Date.now() }],
          })
          return send(200, { mail: { failed: 0 } })
        }
        const seq = /^problems\/(\d+)\/mute$/.exec(action)?.[1]
        const muted = w.problems.find((x) => String(x.seq) === seq)
        if (muted) muted.muted = body.muted ? 1 : 0
        return send(muted ? 200 : 404, muted ? { ok: true } : { error: "This problem is no longer open." })
      }
      const cookie = (name: string) => ({
        "set-cookie": `pb-operator-session=${name}; Path=/; HttpOnly; Secure; SameSite=Strict`,
      })
      const signedIn = (name: string, mfa: "enroll" | "verify") => {
        pending.set(name, mfa)
        return send(200, { data: { ...operators[name], csrf_token: "csrf-fixture", mfa } }, cookie(name))
      }
      const refused = (status: number, code: string, message: string) => answer(refuse(status, code, message))
      const enrollment = {
        secret: "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP",
        otpauth_uri: "otpauth://totp/Paperboat:root?secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP&issuer=Paperboat",
      }
      const recovery_codes = Array.from({ length: 10 }, (_, i) => `ab${i}d-efgh-ijkl-mnop`)
      const codeOk = body.code === "123456"
      if ([...failing].some((path) => url.pathname.startsWith(path)))
        return refused(503, "unavailable", "This part is unavailable.")
      switch (url.pathname) {
        case "/v1/operator/setup":
          return body.token === "invite-FIXTURE-token" && body.name
            ? signedIn("support", "enroll")
            : refused(
                400,
                "invalid_request",
                "This link does not work any more, or the password is shorter than 12 characters or too common.",
              )
        case "/v1/operator/login":
          return body.password === "correct horse battery"
            ? signedIn("admin", "verify")
            : refused(
                401,
                "invalid_credentials",
                "The address or the password is wrong. After five wrong tries nothing is accepted for 15 minutes.",
              )
        case "/v1/operator/logout":
          return send(204, undefined, { "set-cookie": "pb-operator-session=; Path=/; Max-Age=0" })
      }
      // A server with its own accounts: the sign-in requests need no session.
      const own = session.endsWith("-selfhost")
      if (own && ["/v1/auth/links/use", "/v1/auth/providers/company/callback"].includes(url.pathname))
        return send(200, { data: { state: "signed_in", csrf_token: "csrf-fixture" } }, cookie("admin-selfhost"))
      if (own && url.pathname === "/v1/auth/password/forgot") return send(204, undefined)
      if (url.pathname.startsWith("/v1/auth/"))
        return own && url.pathname in selfhostReads
          ? answer(selfhostReads[url.pathname])
          : refused(404, "not_on_this_server", "This server does not have this.")
      if (!me) return refused(401, "unauthenticated", "Sign in required.")
      if (url.pathname === "/v1/operator/me")
        return send(200, {
          data: {
            ...me,
            features: own
              ? selfhostFeatures
              : world(session).size === "none"
                ? ["error_tracker", "pbh"]
                : ["billing", "status_page", "releases", "error_tracker", "analytics", "pbh"],
            mfa: pending.get(session) ?? "verified",
          },
        })
      if (url.pathname === "/v1/operator/passkeys" && req.method === "GET")
        return send(200, {
          data: {
            user_handle: "b3A",
            passkeys: [
              { id: "bWFj", name: "iCloud Keychain", created_at: ago(40 * day), last_used_at: ago(3 * hour) },
              { id: "a2V5", name: "Security key", created_at: ago(90 * day), last_used_at: null },
            ],
            maximum: 10,
            needs_password: true,
          },
        })
      if (url.pathname.startsWith("/v1/operator/")) {
        if (req.headers["x-csrf-token"] !== "csrf-fixture")
          return refused(403, "forbidden", "Operator session or CSRF token is invalid.")
        const step = url.pathname.replace("/v1/operator/", "")
        if (step === "mfa/enroll") return send(200, { data: enrollment })
        if (step === "name") {
          me.name = String(body.name)
          return send(204, undefined)
        }
        if (!codeOk)
          return refused(401, "invalid_code", "That was not accepted. Use the current code from your authenticator.")
        if (step === "password")
          return body.password === "correct horse battery"
            ? send(204, undefined)
            : refused(401, "invalid_code", "That was not accepted. Use the current code from your authenticator.")
        if (step === "mfa/replace") return send(200, { data: enrollment })
        pending.delete(session)
        return send(200, { data: { mfa: "verified", recovery_codes } })
      }
      if (pending.has(session)) return refused(403, "forbidden", "Operator sign-in is required.")
      if (own && url.pathname in selfhostReads) {
        // A question it is asked by POST names no target; what it is told to do does.
        const target = String(req.headers["operator-target"] ?? "")
        if (target) writes.push({ method: req.method ?? "", path: url.pathname, target, reason: "", body })
        return answer(selfhostReads[url.pathname])
      }
      if (url.pathname === "/v1/client-configuration") return answer({ local_access_base_domain: "boats.example.test" })
      const policy = policies.find((x) => x.method === req.method && x.path.test(url.pathname))
      if (!policy || !allowed(me.role, policy.may))
        return refused(403, "forbidden", "This staff role cannot perform this action.")
      if (req.method === "GET") return answer(read(world(session), url, session))
      const wanted = policy.parameter.startsWith("body:")
        ? String(body[policy.parameter.slice(5)])
        : policy.parameter
          ? decodeURIComponent(policy.path.exec(url.pathname)!.groups![policy.parameter])
          : policy.target
      const change: Write = {
        method: req.method ?? "",
        path: url.pathname,
        target: String(req.headers["operator-target"] ?? ""),
        reason: decodeURIComponent(String(req.headers["operator-reason"] ?? "")),
        body,
      }
      if (change.target !== wanted || String(req.headers["idempotency-key"] ?? "").length < 8)
        return refused(
          400,
          "operator_confirmation_required",
          `Confirm Operator-Target: got "${change.target}", want "${wanted}".`,
        )
      if (policy.reason && !change.reason) return refused(400, "operator_reason_required", "Say why.")
      // What one operator read is theirs alone; it is no change to the installation.
      if (url.pathname === "/v1/admin/bell/read") {
        world(session).bell.read = body.marks as S["AdminBellMark"][]
        return send(204, undefined)
      }
      writes.push(change)
      answer(write(world(session), change))
    })
  })
  return new Promise<{
    world: typeof world
    writes: Write[]
    failing: Set<string>
    pending: typeof pending
    close: () => void
  }>((resolve) =>
    server.listen(port, "127.0.0.1", () => resolve({ world, writes, failing, pending, close: () => server.close() })),
  )
}

const seen = Date.now() - 20_000
const watched = [
  {
    id: "site",
    title: "Site and sign-in checks",
    note: "All fine",
    open: 0,
    rows: [{ name: "Website", seen, note: "Answers in 180 ms", ok: true }],
  },
  {
    id: "github",
    title: "Tests and GitHub issues",
    note: "Tests fail on main",
    open: 1,
    rows: [{ name: "Tests", seen: seen - 9 * minute, note: "Red since 3 h", ok: false }],
  },
]
const statusParts = [
  { id: "console", name: "Console", state: "operational", units: [] },
  {
    id: "tunnels",
    name: "Tunnels",
    state: "degraded",
    units: [
      { id: "eu", name: "Europe", state: "degraded" },
      { id: "us-east", name: "US East", state: "operational" },
    ],
  },
  { id: "terminals", name: "Terminals", state: "operational", units: [] },
]
