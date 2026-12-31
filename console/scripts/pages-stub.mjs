// A stub control plane with believable rows for the pages people use every day: Tunnels, Terminals, Recordings,
// Files, Config sync, Team, Usage, Billing, Account and CLI approval. Nothing real is read or sent.
//   node scripts/pages-stub.mjs            # listens on 127.0.0.1:$STUB_PORT (default 4171)
//   PAPERBOAT_SERVER_URL=http://127.0.0.1:4171 WORKOS_REDIRECT_URI=http://127.0.0.1:3171/auth/callback bunx next dev -p 3171
// The pb-dev-session cookie picks the scenario: "rows" (default), "away" (rows, the phone not connected), "empty" (a new account), "many" (long names, several
// pages), "large" (1000 machines, terminals and the like), "failing" (every list answers 503), "slow" (reads never answer), "teams" (several teams: long name, needs approval, SSO, suspended,
// at its limit), "noteam", "slowed" (past the included traffic), "own" (on its own edges), "member" (may not see the policy; in Acme a member), "admin", "billing", "auditor" (that role in Acme). Selecting the workspace works as in production
// (pb-workspace: "personal" or "acme").
import { createServer } from "node:http"
import { readFileSync } from "node:fs"
import { machineTicket } from "./machine-stub.mjs"
import { github, selfhost, selfhostFeatures, signInChanged } from "./selfhost-stub.mjs"

const spec = JSON.parse(readFileSync(new URL("../../server/docs/openapi.json", import.meta.url), "utf8"))
const now = Date.now()
const minute = 60_000
const hour = 60 * minute
const day = 24 * hour
const GB = 1e9
const ago = (ms) => new Date(now - ms).toISOString()
const ahead = (ms) => new Date(now + ms).toISOString()

const deref = (schema) => (schema?.$ref ? deref(spec.components.schemas[schema.$ref.split("/").pop()]) : schema)
function sample(schema, depth = 0) {
  schema = deref(schema)
  if (!schema || depth > 6) return null
  if (schema.allOf) return Object.assign({}, ...schema.allOf.map((part) => sample(part, depth + 1)))
  if (schema.oneOf || schema.anyOf) return sample((schema.oneOf ?? schema.anyOf)[0], depth + 1)
  if (schema.const !== undefined) return schema.const
  if (schema.enum) return schema.enum[0]
  const type = Array.isArray(schema.type) ? (schema.type.includes("null") ? "null" : schema.type[0]) : schema.type
  switch (type) {
    case "object":
      return Object.fromEntries(
        (schema.required ?? []).map((name) => [name, sample(schema.properties?.[name], depth + 1)]),
      )
    case "array":
      return []
    case "integer":
    case "number":
      return 0
    case "boolean":
      return false
    case "string":
      return schema.format === "date-time" ? ago(hour) : ""
    default:
      return null
  }
}
export const named = (name, fields) => ({ ...sample({ $ref: `#/components/schemas/${name}` }), ...fields })
const templates = Object.entries(spec.paths).map(([path, item]) => ({
  re: new RegExp(`^${path.replace(/\{[^}]+\}/g, "[^/]+")}$`),
  schema: (method) =>
    ["200", "201"].map((code) => item[method]?.responses?.[code]?.content?.["application/json"]?.schema).find(Boolean),
}))
export const schemaOf = (path, method = "get") =>
  templates.find((t) => t.re.test(`/v1/${path}`) && t.schema(method))?.schema(method)
/** Adds the required fields a fixture leaves out: the console refuses an answer without them. */
export function complete(schema, value) {
  schema = deref(schema)
  if (!schema || value === null || typeof value !== "object") return value
  if (Array.isArray(value)) return value.map((item) => complete(schema.items, item))
  const parts = [schema, ...(schema.allOf ?? []).map(deref)]
  const out = { ...value }
  for (const part of parts) {
    for (const name of part.required ?? []) if (out[name] === undefined) out[name] = sample(part.properties?.[name])
    for (const [name, child] of Object.entries(part.properties ?? {}))
      if (out[name]) out[name] = complete(child, out[name])
  }
  return out
}
const answerFor = (path) => {
  const schema = schemaOf(path)
  const body = schema && sample(schema)
  return body && "data" in body ? body.data : body
}

const agent = (n, client_name, write_toolsets, used) => ({
  id: `agent_${n}`,
  client_id: `client_01HXYZ${n}`,
  client_name,
  connected_at: ago(n * day),
  last_used_at: used ? ago(used) : null,
  write_toolsets,
  needs_approval: client_name === "opencode",
})
/** Named as the apps name themselves. */
export const agents = [
  agent(1, "claude-code", ["machines", "tunnels"], 35 * minute),
  agent(2, "opencode", [], 5 * hour),
  agent(3, "Claude", ["machines", "tunnels", "network", "team", "account"], 3 * day),
  agent(4, "An agent with a rather long name that somebody wrote", ["account"]),
]

const me = {
  id: "acc_0",
  email: "ana@example.test",
  display_name: "Ana Kovač",
  status: "active",
  role: "user",
  workos_subject: "sub_1",
}
const cap = { configured: true, observed: true }
/** Real names and IDs are long: one machine of the rows has them, so a line that wraps shows in the checks. */
export const longMachine = "machine_8fe5aebf-a265-406e-99a5-5d6aed3ef272"
const realName = "container-20261226t005315z"
const node = { node_id: "node_dd2ed3a5-85d9-4b02-bfa0-9c9d0bb0655c", node_name: "Mumbai 1" }
const machine = (id, alias, platform, online, over = {}) =>
  named("Machine", {
    id,
    alias,
    platform,
    online,
    ownership: "personal",
    owner_account: me.id,
    state: online ? "online" : "offline",
    seat_state: "active",
    architecture: "arm64",
    runtime_versions: { paperboatd: "0.9.0" },
    can_manage: true,
    can_maintain: true,
    network_approved: true,
    permissions: ["terminal", "exec", "managed_ssh", "files", "tunnel_manage", "private_access"],
    capabilities: {
      terminal_host: cap,
      session_host: cap,
      file_receive: cap,
      tunnel_host: cap,
      keep_awake: cap,
      environment_injection: cap,
    },
    assigned_ip: `127.100.1.${id.slice(1)}`,
    last_seen_at: online ? ago(5_000) : ago(26 * hour),
    enrolled_at: ago(40 * day),
    tags: [],
    ...over,
  })
const machines = [
  machine("m1", "homelab", "linux", true),
  machine("m2", "macbook", "darwin", true),
  machine(longMachine, realName, "linux", true, {
    assigned_ip: "127.100.1.3",
    ownership: "team",
    owner_team_id: "acme",
  }),
  machine("m4", "old-thinkpad", "windows", false),
]
/** An app machine: one machine running the Paperboat app, listed with the computers. */
const phone = machine("m5", "Pixel 9", "android", true, {
  device_type: "phone",
  device_type_detected: "phone",
  assigned_ip: undefined,
  tags: ["tag:prod"],
  app: {
    model: "Google Pixel 9",
    os_version: "16",
    app_version: "0.9.0",
    signed_in_at: ago(9 * day),
    waiting_files: 0,
    waiting_bytes: 0,
    waiting_on: [],
    waiting: [],
  },
})
const awayPhone = { ...phone, online: false, state: "offline", last_seen_at: ago(26 * hour) }
const alias = (id) => machines.find((m) => m.id === id).alias

/** Two edges and four relays, for "many"; the other scenarios have no regions. */
const regions = [
  ["mumbai", "Mumbai"],
  ["frankfurt", "Frankfurt"],
  ["virginia", "Virginia"],
  ["singapore", "Singapore"],
]
const latencies = [
  ...regions.slice(0, 2).map(([region, name], i) => ({
    region,
    name,
    role: "edge",
    self_hosted: false,
    placement: i ? "backup" : "primary",
    rtt_ms: 18 + i * 110,
  })),
  ...regions.map(([region, name], i) => ({ region, name, role: "relay", self_hosted: false, rtt_ms: 21 + i * 60 })),
]
const tunnel = (id, name, over = {}) =>
  named("Tunnel", {
    id: `tunnel_${id}`,
    account_id: me.id,
    name,
    desired_state: "active",
    access_mode: "public",
    generation: 1,
    etag: '"1"',
    stable_endpoint: `https://${name}.tunnel.example.test`,
    created_by_host_id: "m1",
    summary_code: "ready",
    created_at: ago(20 * day),
    updated_at: ago(day),
    expires_at: null,
    target: { scheme: "http", address: "localhost:3000" },
    route_count: 1,
    protocols: ["http"],
    ...over,
  })
/** A tunnel that ends with its lease (`pb tunnel 3000`): `lease` is what differs from one that serves. */
const temporary = (id, name, { lease, ...over } = {}) =>
  tunnel(id, name, {
    created_at: ago(15 * minute),
    expires_at: ahead(45 * minute),
    domains: [],
    summary_code: lease?.state ?? "ready",
    ...over,
    lease: {
      route_id: `rte_tunnel_${id}_default`,
      owner_session_id: `session_${id}`,
      owner_session_kind: "local_lease",
      deadline: ahead(45 * minute),
      last_renewed_at: ago(minute),
      state: "ready",
      endpoint_state: "ready",
      ...lease,
    },
  })
const temporaries = [
  temporary("p1", "brave-otter-41"),
  temporary("p2", "quiet-lake-07", {
    created_by_host_id: "m2",
    access_mode: "private",
    target: { scheme: "http", address: "localhost:5173" },
    expires_at: null,
  }),
  temporary("p3", "misty-harbor-88", {
    created_by_host_id: longMachine,
    target: { scheme: "http", address: "localhost:8080" },
    expires_at: ahead(7 * hour),
    lease: { state: "origin_unavailable" },
  }),
]
/** A shared Inbox file, opened by its address only (/tunnels/tunnel_file): it cannot be made permanent. */
const sharedFile = temporary("file", "paper-crane-12", {
  target: { scheme: "file", address: "/home/ana/Inbox/report.html" },
})
const endedTemporaries = Array.from({ length: 6 }, (_, i) => {
  const at = ago((i + 1) * 9 * hour)
  return temporary(`e${i}`, `ended-reef-${i}`, {
    expires_at: at,
    lease: { state: "stopped", endpoint_state: "ended", deadline: at, last_renewed_at: at },
  })
})
const endedLasting = tunnel("e_lasting", "ended-docs", {
  summary_code: "expired",
  expires_at: ago(12 * hour),
})
const stopped = (row) => row.lease?.endpoint_state === "ended"
const tunnels = [
  tunnel("t1", "grafana", { route_count: 2 }),
  tunnel("t2", "home-assistant", { access_mode: "private", target: { scheme: "http", address: "localhost:8123" } }),
  tunnel("t3", "staging-api", {
    created_by_host_id: longMachine,
    summary_code: "origin_unreachable",
    expires_at: ahead(8 * hour),
  }),
  tunnel("t4", "webhooks", { desired_state: "paused", created_by_host_id: "m2" }),
  tunnel("t5", "minecraft", {
    stable_endpoint: "eu.tunnel.example.test:25565",
    target: { scheme: "tcp", address: "localhost:25565" },
    route_count: 2,
    protocols: ["tcp", "udp"],
    region: { id: "reg_eu", name: "Europe", online: true },
  }),
  tunnel("t6", "factorio", {
    stable_endpoint: "eu.tunnel.example.test:24999",
    created_by_host_id: longMachine,
    target: { scheme: "udp", address: "localhost:34197" },
    protocols: ["udp"],
    region: { id: "reg_eu", name: "Europe", online: true },
  }),
  /** Paused by the server when Pro ended. */
  ...["blog", "minecraft-old"].map((name, i) =>
    tunnel(`t${7 + i}`, name, {
      desired_state: "paused",
      paused_by_plan: true,
      upgrade_url: "http://127.0.0.1:3171/billing",
      ...(i && {
        stable_endpoint: "eu.tunnel.example.test:25570",
        target: { scheme: "tcp", address: "localhost:25565" },
        protocols: ["tcp"],
        region: { id: "reg_eu", name: "Europe", online: true },
      }),
    }),
  ),
  tunnel("t9", "offline-app", {
    created_by_host_id: "m4",
    summary_code: "owner_disconnected",
  }),
]
const route = (id, host, over = {}) =>
  named("TunnelRoute", {
    id,
    tunnel_id: "tunnel_t1",
    name: "main",
    protocol: "http",
    host_match: host,
    path_prefix: null,
    origin: { scheme: "http", address: "localhost:3000", preserve_host: false },
    priority: 1,
    desired_state: "active",
    generation: 1,
    etag: '"1"',
    ...over,
  })
/** The one route a temporary tunnel is made with. */
const leasedRoute = (row) =>
  route(
    row.lease.route_id,
    { type: "managed_exact", hostname: row.stable_endpoint.slice(8) },
    { tunnel_id: row.id, origin: { ...row.target, preserve_host: false } },
  )
const routes = [
  route("r1", { type: "managed_exact", hostname: "grafana.tunnel.example.test" }),
  route(
    "r_ended",
    { type: "managed_exact", hostname: "ended-docs.tunnel.example.test" },
    { tunnel_id: "tunnel_e_lasting" },
  ),
  route(
    "r_offline",
    { type: "managed_exact", hostname: "offline-app.tunnel.example.test" },
    { tunnel_id: "tunnel_t9" },
  ),
  route(
    "r2",
    { type: "exact", hostname: "status.example.test" },
    {
      name: "status",
      path_prefix: "/api",
      origin: { scheme: "http", address: "localhost:9090", preserve_host: false },
    },
  ),
  ...["tcp", "udp"].map((protocol) =>
    route(
      `r5_${protocol}`,
      { type: "managed_exact", hostname: "eu.tunnel.example.test" },
      {
        tunnel_id: "tunnel_t5",
        name: protocol,
        protocol,
        origin: { scheme: protocol, address: "localhost:25565", preserve_host: false },
        [`public_${protocol}_port`]: 25565,
      },
    ),
  ),
]
const routeDomains = [
  named("TunnelDomain", {
    id: "d1",
    tunnel_id: "tunnel_t1",
    route_id: "r2",
    hostname: "status.example.test",
    match_type: "exact",
    state: "ready",
    etag: '"1"',
  }),
]

const terminal = (id, name, over = {}) => {
  const machineId = over.machine_id ?? "m1"
  return named("SharedTerminalSession", {
    id: `term_${id}`,
    name,
    named: true, // a person chose it
    created_at: ago(2 * hour),
    machine: machineId,
    state: "running",
    role: "owner",
    can_manage: true,
    owner_account: me.id,
    desired_state: "open",
    runtime_state: "running",
    target: {
      kind: "machine",
      id: machineId,
      name: alias(machineId),
      machine_id: machineId,
      machine_generation: 1,
      status: "online",
      reason: "",
    },
    ...over,
  })
}
const openTerminals = [
  terminal("1", "api server", { in_use: true }),
  // Unnamed: its machine's words ("tail · log") are the title, this name the small line under it.
  terminal("2", "deploy logs", { machine_id: longMachine, named: false }),
  terminal("3", "pairing with Ben", { machine_id: "m2", role: "viewer", can_manage: false, owner_account: "acc_1" }),
  terminal("5", "sail-otter", { named: false }),
  terminal("6", "calm-heron", { named: false, in_use: true }),
  terminal("7", "brave-finch", { named: false }),
  terminal("8", "deploy"),
  terminal("9", "quiet-lynx", { named: false }),
  terminal("4", "backup job", {
    machine_id: "m4",
    state: "unavailable",
    target: {
      kind: "machine",
      id: "m4",
      name: "old-thinkpad",
      machine_id: "m4",
      machine_generation: 1,
      status: "offline",
      reason: "",
    },
  }),
]
/** What the machines say about them, for `stubMachines(context, { terminals: terminalDetails })`: the API does not know it. */
const attached = (account_id, role) => ({
  attachment_id: `at_${account_id}`,
  account_id,
  client_id: "c",
  role,
  connected_at: ago(minute),
})
export const terminalDetails = {
  m1: {
    term_1: {
      title: "vim main.go",
      current_directory: "/home/ana/src/api",
      foreground_process: "vim",
      participants: [attached(me.id, "owner")],
    },
    term_5: {
      title: "Fix the sign-in test",
      current_directory: "/home/ana/src/api",
      foreground_process: "claude",
      status: { state: "needs_you", kind: "permission", app: "claude-code", message: "Allow running the tests?" },
      participants: [],
    },
    term_6: {
      title: "",
      current_directory: "/home/ana/src/app",
      foreground_process: "codex",
      status: { state: "working", app: "codex" },
      participants: [attached(me.id, "owner")],
    },
    term_7: {
      title: "",
      current_directory: "/home/ana/src/site",
      foreground_process: "pi",
      status: { state: "done", app: "pi", message: "Upgraded 12 packages" },
      participants: [],
    },
    term_8: {
      title: "",
      current_directory: "/home/ana/src/site",
      foreground_process: "sh",
      status: { state: "failed" },
      participants: [],
    },
    // Longer than any column: the name is cut before its dot and word.
    term_9: {
      title: "Refactor the deployment so that every environment is built from one definition",
      current_directory: "/home/ana/src/deployment-of-every-environment",
      foreground_process: "claude",
      status: {
        state: "needs_you",
        kind: "question",
        app: "claude-code",
        message: "Remove the old deployment scripts and everything that still refers to them?",
      },
      participants: [],
    },
  },
  [longMachine]: { term_2: { title: "", current_directory: "/var/log", foreground_process: "tail", participants: [] } },
  m2: {
    term_3: {
      title: "",
      current_directory: "/Users/ben",
      foreground_process: "zsh",
      participants: [attached("acc_1", "owner")],
    },
  },
}
const closedTerminals = ["exited", "user_closed", "host_closed", "host_gone"].map((closed_reason, i) =>
  terminal(`c${i}`, ["migrations", "htop", "npm run dev", "old shell"][i], {
    state: "closed",
    desired_state: "closed",
    closed_reason,
    created_at: ago([2 * hour, 27 * hour, 4 * day, 40 * day][i] + 2 * day),
    closed_at: ago([2 * hour, 27 * hour, 4 * day, 40 * day][i]),
    last_active_at: ago([2 * hour, 27 * hour, 4 * day, 40 * day][i]),
  }),
)

const recording = (i, kind, over = {}) =>
  named("Recording", {
    id: `rec_${i}`,
    machine_id: "m1",
    machine_name: "homelab",
    session_id: `term_${i}`,
    kind,
    name_sealed: kind === "exec" ? null : "c2VhbGVk",
    command_sealed: "c2VhbGVk",
    run_as: kind === "exec" ? "ana" : null,
    exit_code: kind === "exec" ? 0 : null,
    key_generation: 1,
    trigger: "manual",
    started_by: me.id,
    accounts: [me.id],
    started_at: ago(i * 5 * hour),
    ended_at: ago(i * 5 * hour - (kind === "exec" ? 9_000 : 14 * minute)),
    bytes: kind === "exec" ? 3_200 : 184_000 * i,
    segments: 1,
    state: "ended",
    archived_segments: 0,
    shareable: (over.state ?? "ended") === "ended",
    share: null,
    ...over,
  })
const recordingShare = (audience, over = {}) =>
  named("RecordingShare", {
    id: "rsh_AAAAAAAAAAAAAAAAAAAAAA",
    audience,
    allowed_emails: audience === "public" ? [] : ["bo@example.test", "*@partner.example.test"],
    expires_at: ago(-6 * day),
    created_by: me.id,
    created_at: ago(day),
    secret_sealed: "c2VhbGVk",
    ...over,
  })
const preferences = { file_transfer_mode: "automatic", env_names_listable: true, terminal_theme: "automatic" }
const recordings = [
  recording(1, "terminal", { state: "recording", ended_at: undefined, started_at: ago(6 * minute) }),
  recording(2, "exec"),
  recording(3, "exec", { exit_code: 1, machine_id: longMachine, machine_name: realName, run_as: "root" }),
  recording(4, "terminal", {
    machine_id: "m2",
    machine_name: "macbook",
    started_by: "acc_1",
    accounts: ["acc_1"],
    share: { audience: "specific_emails", expires_at: ago(-6 * day) },
  }),
  recording(5, "terminal", { state: "deleted" }),
  recording(6, "exec", { machine_id: longMachine, machine_name: realName }),
]

/** Every machine's Inbox: the page reads it from the machine (scripts/machine-stub.mjs), not from this API. */
export const files = [
  ["design-review.pdf", 4.2e6, 8 * minute],
  ["Screenshot 2026-12-20 at 14.02.11.png", 812_000, 2 * hour],
  ["database-dump.sql.gz", 1.9e9, 26 * hour],
  ["notes.md", 2_100, 5 * day],
].map(([name, size, age], i) => ({ id: `f${i}`, name, size, received_at: ago(age), modified_at: ago(age) }))

const emails = ["ana", "ben", "chloe", "dev", "eli"].map((name) => `${name}@example.test`)
const members = emails.map((email, i) =>
  named("TeamMember", {
    account_id: `acc_${i}`,
    email,
    display_name: ["Ana Kovač", "Ben Osei", "Chloe Martin", "", "Eli Tran"][i],
    role: ["owner", "admin", "member", "member", "billing"][i],
    active: true,
    membership_generation: 1,
    joined_at: ago((60 - i * 9) * day),
  }),
)
const apiToken = (id, name, over) =>
  named("ApiToken", {
    id,
    name,
    workspace: "acme",
    created_by: me.id,
    created_by_name: "Ana Kovač",
    created_at: ago(9 * day),
    expires_at: ago(-80 * day),
    last_used_at: ago(2 * hour),
    ...over,
  })
const teamAgents = [
  {
    id: "consent_1",
    name: "claude-code",
    account_id: "acc_1",
    email: "ben@example.test",
    display_name: "Ben Osei",
    needs_approval: false,
    mine: false,
  },
  {
    id: "consent_2",
    name: "cursor",
    account_id: "me",
    email: "ana@example.test",
    display_name: "Ana Kovač",
    needs_approval: true,
    mine: true,
  },
].map((agent) => ({ ...agent, connected_at: ago(9 * day), last_used_at: ago(hour) }))
const apiTokens = [
  apiToken("tok_1", "ci-runner", {
    scope: [{ dst: ["tag:prod"], allow: ["terminal", "exec"] }],
    permissions: { machines: "read", tunnels: "change", config_sync: "read", logs: "read" },
  }),
  apiToken("tok_2", "backup-job", { needs_approval: true, mine: true }),
  // Every permission there is.
  apiToken("tok_3", "release-bot", {
    scope: [
      {
        dst: ["machine:*"],
        allow: [
          "terminal",
          "exec",
          "managed_ssh",
          "files",
          "preview_manage",
          "tunnel_manage",
          "private_access",
          "inspect",
          "replay",
        ],
      },
    ],
    permissions: {
      machines: "change",
      tunnels: "change",
      recipes: "change",
      config_sync: "change",
      env: "change",
      access_policy: "change",
      members: "change",
      logs: "read",
      regions_domains: "change",
    },
  }),
]
const team = named("TeamTeam", {
  env_status: "ready",
  team_id: "acme",
  owner_account: me.id,
  display_name: "Acme",
  generation: 3,
  approve_new_machines: true,
  allow_private_access: false,
  member_count: 5,
  machine_count: 3,
  my_role: "owner",
  machine_requests: [
    { machine_id: "m9", alias: "eli-laptop", requested_by: "acc_4", state: "pending", requested_at: ago(hour) },
  ],
  machine_grants: [
    {
      machine_id: "m1",
      audience: "all_members",
      capabilities: ["terminal", "exec", "files"],
      generation: 1,
      active: true,
    },
    {
      machine_id: "m1",
      audience: "selected_member",
      account_id: "acc_1",
      capabilities: ["managed_ssh"],
      generation: 1,
      active: true,
    },
  ],
})
// Teams the "teams" scenario adds beside Acme.
const otherTeams = [
  {
    id: "platform",
    name: "Platform Reliability and Developer Infrastructure, Europe",
    kind: "team",
    role: "member",
    approve_new_machines: true,
  },
  { id: "design", name: "Design", kind: "team", role: "admin" },
  { id: "full", name: "At its limit", kind: "team", role: "admin" },
  { id: "bank", name: "Bank", kind: "team", role: "member", sso_required: true, sso_signed_in: false },
  { id: "old", name: "Old project", kind: "team", role: "owner" },
]
const otherTeam = (id) =>
  named("TeamTeam", {
    env_status: "ready",
    team_id: id,
    owner_account: me.id,
    display_name: id,
    generation: 1,
    suspended: id === "old",
    my_role: "admin",
    machine_requests: state.shares
      .filter((s) => s.team === id && s.pending)
      .map((s) => ({
        machine_id: s.machine,
        alias: alias(s.machine),
        requested_by: me.id,
        state: "pending",
        requested_at: ago(minute),
      })),
  })
const sharedInto = (id) =>
  state.shares
    .filter((s) => s.team === id && !s.pending)
    .map((s) =>
      named("TeamMachine", {
        machine_id: s.machine,
        alias: alias(s.machine),
        owner_account: me.id,
        state: "online",
        online: true,
        configured_capabilities: [],
        generation: 1,
        active: true,
      }),
    )
const invitations = [
  named("TeamInvitationSummary", {
    invitation_id: "inv_1",
    team_id: "acme",
    role: "member",
    state: "pending",
    email: "farah@example.test",
    created_by: me.id,
    created_by_email: me.email,
    created_by_name: me.display_name,
    expires_at: ahead(12 * day),
    created_at: ago(2 * day),
    last_sent_at: ago(2 * day),
    from_directory: false,
    delivery_state: "sent",
  }),
  named("TeamInvitationSummary", {
    invitation_id: "inv_2",
    team_id: "acme",
    role: "admin",
    state: "pending",
    email: "gus.with.a.long.address@engineering.example.test",
    created_by: "acc_1",
    created_by_email: "ben@example.test",
    created_by_name: "Ben Osei",
    expires_at: ahead(3 * day),
    created_at: ago(5 * day),
    last_sent_at: null,
    from_directory: false,
    delivery_state: "failed",
  }),
]

const syncs = [
  {
    machine_id: "m1",
    state: "healthy",
    mode: "bidirectional",
    repository_name: "ana/dotfiles",
    managed_path_count: 14,
    source: "machine",
    last: 4 * minute,
  },
  {
    machine_id: "m2",
    state: "conflict",
    mode: "bidirectional",
    repository_name: "ana/dotfiles",
    managed_path_count: 14,
    source: "tag_rule",
    last: 3 * hour,
    conflicts: [{ path: ".config/nvim/init.lua", bytes: 2210, reason: "both_changed" }],
  },
  {
    machine_id: longMachine,
    state: "healthy",
    mode: "pull_only",
    repository_name: "acme/server-config",
    managed_path_count: 3,
    source: "team",
    adopted_team_id: "acme",
    last: 20 * minute,
  },
].map(({ last, ...row }) => ({
  environment_id: `env_${row.machine_id}`,
  alias: alias(row.machine_id),
  repository_id: "repo_1",
  assignment_version: 1,
  consent_state: "accepted",
  remote_revision: "abc123",
  automatic_updates: true,
  conflicts: [],
  review: [],
  skipped: [],
  recovery_actions: [],
  last_successful_sync_at: ago(last),
  last_attempt_at: ago(last),
  ...row,
}))
const idleSync = {
  machine_id: "m4",
  environment_id: "env_m4",
  alias: "old-thinkpad",
  state: "disabled",
  mode: "disabled",
  automatic_updates: false,
  managed_path_count: 0,
  conflicts: [],
  review: [],
  skipped: [],
  recovery_actions: [],
}

const product = (code, name, catalog_type, unit_amount, interval, over = {}) => ({
  code,
  name,
  catalog_type,
  unit_amount,
  currency: "usd",
  interval,
  price_verified: true,
  version: 1,
  ...over,
})
const plan = (allowance_bytes, limits) => ({ plan: { allowance_bytes, relay_mbit: 100, throttle_mbit: 1, limits } })
const proPlan = plan(100 * GB, {
  machines: 1000,
  publications: 100,
  browser_terminals: 100,
  raw_tunnels: 10,
})
const teamPlan = plan(100 * GB, {
  machines: null,
  publications: null,
  browser_terminals: null,
  raw_tunnels: 10,
})
const personalProducts = [
  product("pro-month", "Paperboat Pro (month)", "personal_subscription", 800, "month", proPlan),
  product("pro-year", "Paperboat Pro (year)", "personal_subscription", 8000, "year", proPlan),
  product("bandwidth", "Bandwidth", "top_up", 500, "one_time", { unit_bytes: 100 * GB, max_quantity: 100 }),
]
const teamProducts = [
  product("team-month", "Paperboat Teams (month)", "team_subscription", 1500, "month", teamPlan),
  product("team-year", "Paperboat Teams (year)", "team_subscription", 15000, "year", teamPlan),
  product("addon-saml-month", "SAML", "team_addon", 12500, "month"),
  product("bandwidth", "Bandwidth", "top_up", 500, "one_time", { unit_bytes: 100 * GB, max_quantity: 100 }),
]
const billing = (over) =>
  named("BillingWorkspace", {
    state: "active",
    can_manage: true,
    cancel_at_period_end: false,
    members: 1,
    usage_bytes: 1.4 * GB,
    allowance_bytes: 8 * GB,
    allowance_period_start: ago(18 * day),
    allowance_period_end: ahead(12 * day),
    relay_mbit: 100,
    throttle_mbit: 1,
    topups: [],
    limits: {
      machines: { used: 4, limit: 100 },
      publications: { used: 7, limit: 100 },
      browser_terminals: { used: 2, limit: 10 },
      raw_tunnels: { used: 0, limit: 1 },
    },
    ...over,
  })
const freeBilling = billing({ id: "personal:acc_0", state: "active", browser_sign_in_required: true })
Object.assign(freeBilling.limits, { raw_tunnels: { used: 0, limit: 0 } })
const teamBilling = billing({
  id: "team:acme",
  product_code: "team-month",
  product: teamProducts[0],
  members: 5,
  seats_bought: 8,
  seats_used: 7,
  period_start: ago(18 * day),
  period_end: ahead(12 * day),
  allowance_bytes: 1600 * GB,
  usage_bytes: 420 * GB,
  allowance_seats: 8,
  allowance_per_seat_bytes: 200 * GB,
  limits: {
    machines: { used: 4, limit: null },
    publications: { used: 7, limit: null },
    browser_terminals: { used: 2, limit: null },
    raw_tunnels: { used: 0, limit: null },
  },
})

const pathBytes = (mode, bytes) => ({
  mode,
  hosting: "managed",
  ...node,
  upload_bytes: Math.round(bytes * 0.4),
  download_bytes: Math.round(bytes * 0.6),
})
/** Usage for the window asked for: hour buckets up to 48 hours, whole days after, as the server's. `rest` makes the total more than its paths. */
function usageOf(url, { empty, rest }) {
  const end = Date.parse(url.searchParams.get("end") ?? "") || now
  const start = Date.parse(url.searchParams.get("start") ?? "") || end - 7 * day
  const size = end - start > 48 * hour ? day : hour
  const first = Math.floor(start / size) * size
  const series = Array.from({ length: Math.ceil((end - first) / size) }, (_, i) => {
    const wave = (size / hour) * (0.15 + Math.abs(Math.sin(i * 1.7)) * (0.4 + 0.6 * Math.sin(i / 5) ** 2))
    const by_path = empty
      ? []
      : [
          { ...pathBytes("direct", 5e6 * wave), hosting: "none" },
          pathBytes("relay", 2e6 * wave * (1 + Math.sin(i))),
          { ...pathBytes("relay", 0.6e6 * wave), hosting: "self_hosted" },
          pathBytes("edge", 3e6 * wave * (1 + Math.cos(i * 0.8))),
        ]
    const sum = (field) => by_path.reduce((total, path) => total + path[field], 0)
    return {
      start: new Date(Math.max(first + i * size, start)).toISOString(),
      upload_bytes: sum("upload_bytes") + (rest ? Math.round(1.5e6 * wave) : 0),
      download_bytes: sum("download_bytes"),
      by_path,
    }
  })
  const totals = { upload_bytes: 0, download_bytes: 0, by_path: [] }
  for (const point of series) {
    totals.upload_bytes += point.upload_bytes
    totals.download_bytes += point.download_bytes
    for (const { mode, hosting, upload_bytes, download_bytes } of point.by_path) {
      let row = totals.by_path.find((each) => each.mode === mode && each.hosting === hosting)
      if (!row) totals.by_path.push((row = { mode, hosting, upload_bytes: 0, download_bytes: 0 }))
      row.upload_bytes += upload_bytes
      row.download_bytes += download_bytes
    }
  }
  // Three machines share it 60/30/10.
  const share = (bytes, i) => Math.round(bytes * [0.6, 0.3, 0.1][i])
  const resources = empty
    ? []
    : machines.slice(0, 3).map((m, i) => {
        const paths = totals.by_path.map((path) => ({
          ...path,
          ...node,
          upload_bytes: share(path.upload_bytes, i),
          download_bytes: share(path.download_bytes, i),
        }))
        return {
          resource_kind: "machine",
          resource_id: m.id,
          resource_name: m.alias,
          machine_id: m.id,
          machine_name: m.alias,
          paths,
          upload_bytes: share(totals.upload_bytes, i),
          download_bytes: share(totals.download_bytes, i),
          path_pagination: { limit: 200, offset: 0, total: paths.length, next_offset: null },
        }
      })
  return {
    start: new Date(start).toISOString(),
    end: new Date(end).toISOString(),
    updated_at: ago(0),
    coverage: { edge: true, native: true, note: "" },
    totals,
    series,
    items: resources,
    pagination: { limit: 200, offset: 0, total: resources.length, next_offset: null },
  }
}
const hostedOf = (usage) =>
  usage.totals.by_path
    .filter((p) => p.hosting === "managed")
    .reduce((sum, p) => sum + p.upload_bytes + p.download_bytes, 0)

const cliSessions = [
  { client_label: "macbook", device_type: "desktop", os: "darwin", machine_id: "m2", last: 3 * minute },
  { client_label: "homelab", device_type: "server", os: "linux", machine_id: "m1", last: hour },
  { client_label: "Pixel 9", device_type: "app", os: "android", machine_id: null, last: 5 * hour },
].map(({ last, ...row }, i) => ({
  cli_client_session_id: `cli_${i}`,
  created_at: ago(30 * day),
  last_used_at: ago(last),
  expires_at: ahead(60 * day),
  state: "active",
  ...row,
}))

const long = "a-very-long-name-that-somebody-really-gave-to-their-production-machine"
const longName = (value, i) => `${value}-${long}-${i}`.slice(0, 63)
const spread = (rows, count, change) =>
  Array.from({ length: count }, (_, i) => ({ ...rows[i % rows.length], ...change(rows[i % rows.length], i) }))
const manyTemporaries = spread(temporaries, 72, (row, i) => ({
  id: `${row.id}_${i}`,
  name: longName("river", i),
  stable_endpoint: `https://${longName("river", i)}.tunnel.example.test`,
}))
const manyTunnels = spread(tunnels, 72, (row, i) => ({
  id: `${row.id}_${i}`,
  name: longName(row.name, i),
  stable_endpoint: `https://${longName(row.name, i)}.tunnel.example.test`,
}))
const manyTerminals = spread(openTerminals, 72, (row, i) => ({
  id: `${row.id}_${i}`,
  name: longName(row.name, i),
}))
const manyRecordings = spread(recordings, 72, (row, i) => ({
  id: `${row.id}_${i}`,
  machine_name: longName(row.machine_name, i),
}))

// Rows for measuring: 1000 of everything a list can hold, with ordinary names.
const thousand = (rows, change) => spread(rows, 1000, (row, i) => ({ id: `${row.id}_${i}`, ...change?.(row, i) }))
const large = {
  machines: thousand(machines, (row, i) => ({
    alias: `${row.alias}-${i}`,
    assigned_ip: `127.100.${1 + (i >> 8)}.${i & 255}`,
  })),
  temporaries: thousand(temporaries, (_, i) => ({
    name: `brave-otter-${i}`,
    stable_endpoint: `https://brave-otter-${i}.tunnel.example.test`,
  })),
  tunnels: thousand(tunnels, (row, i) => ({
    name: `${row.name}-${i}`,
    stable_endpoint: `https://${row.name}-${i}.tunnel.example.test`,
  })),
  terminals: thousand(openTerminals, (row, i) => ({ name: `${row.name} ${i}` })),
  recordings: thousand(recordings),
}

/** One page of rows by offset or by cursor, whichever the caller used. */
function paged(rows, url) {
  const limit = Number(url.searchParams.get("limit") ?? 50)
  const offset = Number(url.searchParams.get("offset") ?? url.searchParams.get("cursor") ?? 0) || 0
  const next = offset + limit < rows.length ? offset + limit : null
  return {
    items: rows.slice(offset, offset + limit),
    total: rows.length,
    next_cursor: next === null ? "" : String(next),
    pagination: {
      limit,
      offset,
      total: rows.length,
      next_offset: next,
      next_cursor: next === null ? "" : String(next),
    },
  }
}

const policyGroups = `  // People who carry the pager.
  "groups": { "group:platform": ["user:sam@example.test", "user:alex@example.test"] },
`
const policyFile = (rules) => `{
${policyGroups}  "tags": { "tag:prod": ["role:admin"], "tag:staging": ["group:platform"] },
  "default_access": { "tunnels": "public" },
  "allow_private_access": true,
  "approve_new_machines": true,
  "rules": [
${rules.map((rule) => `    ${rule},`).join("\n")}
  ],
  "tests": [
    { "src": "user:sam@example.test", "dst": "tag:prod", "allow": ["terminal"] },
  ],
}
`
const shared = [
  '{ "src": ["role:owner"], "dst": ["machine:*"], "allow": ["terminal", "exec", "files"] }',
  '{ "src": ["group:platform"], "dst": ["tag:staging"], "allow": ["terminal", "exec"] }',
]
const defaultPolicy = policyFile([
  ...shared,
  '{ "src": ["role:admin"], "dst": ["tag:prod"], "allow": ["terminal", "recording_view"] }',
  '{ "src": ["role:member"], "dst": ["tag:staging"], "allow": ["files"] }',
])
// pb-stub=newrules: Acme's policy with who watches, who types and who looks after a machine.
const newRulesPolicy = policyFile([
  ...shared,
  '{ "src": ["group:platform"], "dst": ["tag:staging"], "allow": ["terminal_control"] }',
  '{ "src": ["role:member"], "dst": ["tag:prod"], "deny": ["terminal_watch"] }',
  '{ "src": ["group:platform"], "dst": ["machine:*"], "allow": ["machine_manage"] }',
]).replace('  "rules"', '  "terminal_sharing": "emails",\n  "rules"')
// History: v2 lacks a rule and allows less on production; v1 is the same as the current file.
const earlierPolicy = policyFile([...shared, '{ "src": ["role:admin"], "dst": ["tag:prod"], "allow": ["terminal"] }'])
const versionRows = [3, 2, 1].map((version) => ({
  version,
  digest: `d${version}`,
  created_at: ago((4 - version) * day),
  author: `user:${emails[1]}`,
  message: version === 2 ? "Staging only" : "",
  gained: version === 2 ? 1 : 0,
  lost: 0,
  kind: "saved",
}))
const policyView = (workspace, policy = defaultPolicy) =>
  named("PolicyView", {
    workspace,
    version: 3,
    // Personal has no groups.
    policy:
      workspace === "personal"
        ? policy.replace(policyGroups, "").replaceAll("group:platform", "user:sam@example.test")
        : policy,
    digest: "x",
    updated_at: ago(day),
    updated_by: `user:${emails[1]}`,
    can_edit: "all",
    names: {
      users: emails,
      user_names: Object.fromEntries(
        members.filter((row) => row.display_name).map((row) => [row.email, row.display_name]),
      ),
      groups: workspace === "personal" ? [] : ["group:platform"],
      tags: ["tag:prod"],
      machines: machines.map((row) => row.alias),
      tunnels: ["grafana"],
      services: ["homelab/nas"],
    },
    actions: {
      machine: [
        "terminal",
        "exec",
        "managed_ssh",
        "files",
        "tunnel_manage",
        "private_access",
        "inspect",
        "replay",
        ...(workspace !== "personal" ? ["record", "recording_view"] : []),
        "publish_service",
        "public_tunnel",
        "exit_node",
      ],
      tunnel: ["inspect", "replay"],
      service: ["private_access"],
      env: workspace !== "personal" ? ["env_read", "env_write"] : [],
    },
  })

/** What a role of Acme other than its owner is told differently (server/ee/roles_postgres_test.go says who is refused). */
const teamRoles = ["admin", "billing", "auditor", "member"]
const refusedReads = [
  [/^workspaces\/acme\/policy/, ["billing", "member"]],
  [/^teams\/acme\/(identity|audit-streams)$/, ["billing", "member"]],
  [/^teams\/acme\/bucket$/, ["billing", "auditor", "member"]],
]
function asRole(role, path, data) {
  const admin = role === "admin"
  if (refusedReads.some(([pattern, roles]) => pattern.test(path) && roles.includes(role)))
    return {
      refused: 403,
      code: path.endsWith("policy") ? "policy_read_forbidden" : "forbidden",
      message: "Your role in this team cannot see this.",
    }
  if (path === "workspaces")
    return { ...data, items: data.items.map((row) => (row.id === "acme" ? { ...row, role } : row)) }
  if (path === "teams/acme") return { ...data, my_role: role, owner_account: "acc_1" }
  if (path === "teams/acme/members")
    return {
      ...data,
      items: data.items.map((row) => ({
        ...row,
        role: row.account_id === me.id ? role : row.account_id === "acc_1" ? "owner" : row.role,
      })),
    }
  if (path === "billing/workspaces/teams/acme") return { ...data, can_manage: role === "billing" }
  if (path === "teams/acme/identity") return { ...data, can_manage: admin, can_map_admins: role === "owner" }
  if (path === "workspaces/acme/policy") return { ...data, can_edit: admin ? "all" : "none" }
  if (path === "workspaces/acme/tags") return { ...data, can_edit: admin ? "all" : "none" }
  if (path === "machines" && !admin)
    return { ...data, items: data.items.map((row) => ({ ...row, can_manage: false, can_maintain: false })) }
  if (/^machines\/[^/]+$/.test(path) && !admin) return { ...data, can_manage: false, can_maintain: false }
  return data
}

function answer(path, url, scenario, wrote, workspace = "personal", teamEmpty = false) {
  if (path.startsWith("teams/acme/machine-access/"))
    return {
      machine_id: path.split("/").at(-1),
      items: ["", ...url.searchParams.getAll("account_id")].map((account_id) => ({
        account_id,
        granted: account_id === "" ? ["terminal", "files"] : account_id === "acc_1" ? ["managed_ssh"] : [],
        policy: account_id === "acc_2" ? ["exec", "tunnel_manage"] : ["exec"],
        blocked: account_id === "acc_2" ? ["private_access"] : [],
        always: account_id === me.id ? ["tunnel_manage"] : [],
      })),
    }
  const empty = scenario === "empty"
  const many = scenario === "many"
  const q = (url.searchParams.get("q") ?? "").toLowerCase()
  const at = url.searchParams.get("machine_id") ?? url.searchParams.get("machine")
  const big = scenario === "large" ? large : null
  const pick = (rows, longer, machineOf = () => undefined, text = JSON.stringify) =>
    (empty ? [] : many || big ? longer : rows).filter(
      (row) => (!at || machineOf(row) === at) && (!q || text(row).toLowerCase().includes(q)),
    )
  const phones = { rows: phone, away: awayPhone }
  const own = empty ? [] : phones[scenario] ? [...machines, phones[scenario]] : (big?.machines ?? machines)
  // On Free a public link is gated in browsers; one resource read also says which teams it is attached to.
  const gate = (row) =>
    row.access_mode === "public" && scenario !== "pro" ? { ...row, effective_access: "signin_required_free" } : row
  const one = (row) =>
    row && {
      ...gate(row),
      attached_team_ids: /_[pt]1$/.test(row.id) ? ["acme"] : [],
      access_choices: ["private", "people", "public"],
    }
  let m
  switch (path) {
    case "auth/csrf":
      return { csrf_token: "stub" }
    case "me":
      return me
    case "me/preferences":
      return preferences
    case "workspaces":
      return {
        items: [
          {
            id: "personal",
            name: "Personal",
            kind: "personal",
            role: "owner",
            default_access: { tunnels: "public" },
          },
          ...(empty || scenario === "noteam"
            ? []
            : [
                {
                  id: "acme",
                  name: "Acme",
                  kind: "team",
                  role: "owner",
                  default_access: { tunnels: "public" },
                },
              ]),
          ...(scenario === "teams"
            ? otherTeams.map((team) => ({ ...team, default_access: { tunnels: "public" } }))
            : []),
        ],
      }
    case "activity":
      return {
        items: empty
          ? []
          : [
              named("ActivityEvent", {
                id: "event_f430af19-db74-4e36-8600-c860ff209681",
                occurred_at: ago(3 * minute),
                action: "machine.renamed",
                area: "machines",
                phrase: "Renamed the machine",
                actor: { kind: "user", id: me.id, display_name: "Ana Kovač" },
                target: { kind: "machine", id: longMachine, name: realName },
                machine: { id: longMachine, name: realName },
                result: "success",
              }),
            ],
        retention_days: 30,
      }
    case "flows":
      return {
        items: empty
          ? []
          : [
              named("Flow", {
                id: "1",
                started_at: ago(5 * minute),
                last_seen: ago(4 * minute),
                ended_at: ago(4 * minute),
                duration_ms: minute,
                source: { account_id: me.id, email: me.email, machine_id: "m2", machine_name: "macbook" },
                destination: { machine_id: longMachine, machine_name: realName, target: "" },
                protocol: "terminal",
                path: { mode: "relay", ...node },
                outcome: "allowed",
                count: 1,
              }),
            ],
        retention_days: 30,
        dropped: 0,
      }
    case "mcp-clients":
      return paged(empty ? [] : agents, url)
    case "announcements":
      return { banner: null, notices: [], unread: 0 }
    case "client-configuration":
      return {
        ...answerFor(path),
        issuer: "https://api.example.test",
        support_email: "help@example.test",
        usage_statistics: { host: "https://stats.example.test", key: "phc_check" },
        status_url: "https://status.example.test",
        installer_base_url: "https://get.example.test",
        shared_file_max_bytes: 2 ** 31,
        features: ["billing", "team_sso", "team_scim", "audit_streams", "config_sync", "github", "mail"],
        local_access_base_domain: "boats.test", // as long as a real one, so a name fits a phone row as it does live
        tunnel_base_domain: "tunnel.example.test",
        runtime_base_domain: "run.example.test",
        purchase_consent: {
          version: "stub",
          text: "The plan renews until you cancel it. Payments are not refunded except where the law requires it. The service starts at once.",
        },
      }
    case "machines": {
      const [wanted, on] = [url.searchParams.get("state"), url.searchParams.get("platform")]
      return paged(
        own
          .filter(
            (row) =>
              (url.searchParams.get("source") !== "recipe" || !row.app) &&
              (!q || row.alias.includes(q)) &&
              (!wanted || row.state === wanted) &&
              (!on || row.platform === (on === "macos" ? "darwin" : on)),
          )
          .map((row) => (url.searchParams.get("source") === "recipe" ? { recipe: "web-app", ...row } : row))
          .map((row) => (big && row.online ? { ...row, last_seen_at: new Date().toISOString() } : row)),
        url,
      )
    }
    case "edges":
      return {
        items: many ? regions.slice(0, 2).map(([id, name]) => ({ id, name, status: "ready" })) : [],
        next_cursor: "",
        observed_at: ago(0),
      }
    case "machines/running-counts":
      return {
        items: own.slice(0, 200).map((row) => ({ machine_id: row.id, terminals: row.online ? 1 : 0, tunnels: 0 })),
      }
    case "machines/overview":
      return {
        machine_count: own.filter((row) => !row.app).length,
        machine_limit: 100,
        available_machines: own.filter((row) => row.online && !row.app).length,
        bootstrap_command: "curl -fsSL https://get.example.test | sh",
      }
    case "machines/summary": {
      const online = many ? 1208 : own.filter((row) => row.online).length
      const total = many ? 4096 : own.length
      const on = (platform) => own.filter((row) => row.platform === platform).length
      return {
        total,
        by_state: { online, offline: total - online, pending: 0 },
        by_platform: many
          ? { linux: 3000, macos: 96, windows: 1000, android: 0, app: 0 }
          : {
              linux: on("linux"),
              macos: on("darwin"),
              windows: on("windows"),
              android: on("android"),
              app: on("android"),
            },
      }
    }
    // What runs first, as server/internal/httpapi/publication_handlers.go lists it; `lifetime` narrows it to one kind.
    case "tunnels": {
      // One app has a tunnel; no other service has.
      const service = url.searchParams.get("service_id")
      if (service) {
        const mine = tunnels.filter((row) =>
          routes.some((r) => r.tunnel_id === row.id && r.origin?.service?.id === service),
        )
        return paged(service === "svc1" ? tunnels.slice(0, 1) : mine, url)
      }
      const lifetime = url.searchParams.get("lifetime")
      const machineOf = (row) => row.created_by_host_id
      if (lifetime === "lasting") return paged(pick(tunnels, big?.tunnels ?? manyTunnels, machineOf).map(gate), url)
      const found = (rows, longer) =>
        pick(rows, longer, machineOf)
          .map(gate)
          .sort((a, b) => b.created_at.localeCompare(a.created_at))
      const at = (wanted) => (row) => (row.desired_state === "paused") === (wanted === "paused")
      const every = found(
        [...state.temporaries, ...tunnels],
        [...(big?.temporaries ?? manyTemporaries), ...(big?.tunnels ?? manyTunnels)],
      ).filter((row) => !stopped(row))
      const groups = {
        live: every.filter(at("live")),
        paused: every.filter(at("paused")),
        ended: found(
          [...state.temporaries.filter(stopped), ...endedTemporaries, endedLasting],
          [...endedTemporaries, endedLasting],
        ),
      }
      const wanted = url.searchParams.get("state")
      return {
        ...paged(wanted ? groups[wanted] : [...groups.live, ...groups.paused], url),
        counts: { live: groups.live.length, paused: groups.paused.length },
      }
    }
    case "terminal-sessions": {
      const closed = url.searchParams.get("closed") === "true"
      const ownOnly = (url.searchParams.get("workspace") ?? workspace) === "personal"
      const rows = (
        closed
          ? pick(closedTerminals, closedTerminals, (row) => row.target.machine_id)
          : pick(openTerminals, big?.terminals ?? manyTerminals, (row) => row.target.machine_id)
      ).filter((row) => !ownOnly || row.owner_account === me.id)
      return paged(rows, url)
    }
    case "config-sync/team-requests":
      return { items: empty ? [] : state.teamSyncRequests }
    case "config-sync/status": {
      const wanted = url.searchParams.get("state")
      const withTeamRequest = (row) => {
        const request = state.teamSyncRequests.find((each) => each.machine_id === row.machine_id)
        return request ? { ...row, team_request: request } : row
      }
      const rows = (
        scenario === "unsynced"
          ? [{ ...idleSync, machine_id: "m1", environment_id: "env_m1", alias: "homelab" }]
          : wanted === "disabled"
            ? [idleSync]
            : wanted === "conflict"
              ? syncs.filter((row) => row.state === "conflict")
              : at
                ? [...syncs, idleSync]
                : syncs
      ).map(withTeamRequest)
      return paged(
        pick(rows, rows, (row) => row.machine_id),
        url,
      )
    }
    case "config-repositories":
      return paged(
        empty
          ? []
          : [
              {
                id: "repo_1",
                provider: "github",
                external_ref: "gh_1",
                display_name: "ana/dotfiles",
                machine_count: 2,
              },
              {
                id: "repo_2",
                provider: "git",
                external_ref: "git@git.example.test:ana/server-config.git",
                display_name: "",
                machine_count: 0,
              },
            ].map((row) => named("ConfigRepository", row)),
        url,
      )
    case "config-repositories/candidates":
      return {
        items: ["dotfiles", "infra", "notes"].map((name) => ({
          external_id: `gh_${name}`,
          display_name: `ana/${name}`,
          default_branch: "main",
          private: true,
        })),
        failed_accounts:
          scenario === "many"
            ? [
                {
                  account_id: "2",
                  login: "northwind-ana",
                  code: "github_reconnect_required",
                  message: "GitHub no longer accepts this connection. Connect the account again.",
                },
              ]
            : [],
        next_cursor: "",
      }
    case "github/status":
      return named("GitHubStatus", {
        accounts: (empty
          ? []
          : scenario === "many"
            ? ["ana-kovac", "northwind-ana", "ana-side-projects"]
            : ["ana-kovac"]
        ).map((login, i) =>
          named("GitHubAccount", {
            id: String(i + 1),
            login,
            missing_scopes: [],
            install_required: false,
            reconnect_required: login === "northwind-ana",
          }),
        ),
      })
    case "team-inbox/requests":
      return paged([], url)
    case "team-invitations":
      return { items: [] }
    case "usage":
      return usageOf(url, { empty, rest: many })
    case "domains":
      // pb-dev-session=waiting: two domains whose DNS is not right yet (check-narrow.mjs).
      if (scenario === "waiting")
        return {
          total: 2,
          pagination: { limit: 50, offset: 0, total: 2, next_offset: null },
          items: [
            ["waiting.example.test", { dns_health: "missing" }],
            [
              "elsewhere.example.test",
              {
                dns_health: "wrong_address",
                dns_failure: { code: "wrong_record", message: "The record points elsewhere." },
              },
            ],
          ].map(([hostname, dns], index) =>
            named("WorkspaceDomain", {
              id: `domain_w${index}`,
              hostname,
              workspace: "personal",
              state: "pending_dns",
              certificate: { state: "pending" },
              records: [],
              observed_records: [],
              used_by: [],
              ...dns,
            }),
          ),
        }
      return {
        pagination: { total: empty ? 0 : 1, next_offset: null },
        items: empty
          ? []
          : [
              named("WorkspaceDomain", {
                id: "domain_1",
                hostname: "example.test",
                workspace: "personal",
                state: "verified",
                certificate: { state: "ready" },
                dns_health: "healthy",
                records: [],
                observed_records: [],
                used_by: [{ kind: "tunnel", id: "tunnel_t1", name: "grafana", hostname: "status.example.test" }],
                created_at: ago(9 * day),
              }),
            ],
      }
    case "billing/workspaces/personal":
      return scenario === "pro"
        ? billing({
            id: "personal:acc_0",
            product_code: "pro-month",
            product: personalProducts[0],
            period_start: ago(18 * day),
            period_end: ahead(12 * day),
            allowance_bytes: 200 * GB,
            usage_bytes: 63 * GB,
          })
        : {
            ...freeBilling,
            usage_bytes:
              scenario === "slowed"
                ? 8_300_000_000
                : hostedOf(usageOf(new URL(`http://stub/?start=${freeBilling.allowance_period_start}`), { empty })),
            ...(scenario === "slowed" && { throttled: true }),
            ...(scenario === "own" && {
              limits: {
                ...freeBilling.limits,
                publications: { used: 7, limit: null, self_hosted: true },
                raw_tunnels: { used: 1, limit: null, self_hosted: true },
              },
            }),
          }
    case "billing/workspaces/personal/products":
      return { items: [...personalProducts, ...teamProducts.filter((p) => p.catalog_type === "team_subscription")] }
    case "billing/workspaces/teams/acme":
      return teamBilling
    case "billing/workspaces/teams/acme/products":
      return { items: teamProducts }
    case "auth/cli-client-sessions":
      return paged(empty ? [] : cliSessions, url)
    case "account/deletion-preview":
      return named("AccountDeletionPreview", {
        account_email: me.email,
        machines: 4,
        env_vaults: 1,
        tunnels: 4,
        config_sync: true,
        inbox_items: 4,
        api_tokens: 2,
        teams_deleted: [],
        teams_blocking: empty ? [] : [{ slug: "acme", name: "Acme", members: 5 }],
      })
    case "teams/acme":
      return team
    case "workspaces/acme/api-tokens": {
      const rows = empty || url.searchParams.get("state") === "ended" ? [] : apiTokens
      return { items: rows, total: empty ? 0 : apiTokens.length, ended_total: 0, next_cursor: "" }
    }
    case "teams/acme/members": {
      const found = members.filter((m) => `${m.display_name} ${m.email}`.toLowerCase().includes(q))
      return { items: found, next_cursor: "", total: found.length }
    }
    case "teams/acme/machine-access": {
      const rows = teamEmpty
        ? []
        : sharedInto("acme").map((m, i) => ({
            machine_id: m.machine_id,
            team: i === 0 ? ["terminal", "exec", "files"] : [],
            people: i === 0 ? 1 : i === 1 ? 3 : 0,
          }))
      return { items: rows, next_cursor: "", total: rows.length }
    }
    case "teams/acme/machines": {
      // pb-stub=teamnomachines: Acme has no machine yet (the team page's reads arrive from the server, so no browser route can empty this list).
      const rows = teamEmpty ? [] : sharedInto("acme")
      return { items: rows, next_cursor: "", total: rows.length }
    }
    case "teams/acme/grants":
      return {
        items: [
          named("TeamGrant", {
            account_id: "acc_1",
            resource_kind: "tunnel",
            resource_id: "tunnel_t1",
            permission: "use",
            active: true,
          }),
        ],
        next_cursor: "",
        total: 1,
      }
    case "teams/acme/invitations":
      return { items: invitations }
    case "teams/acme/recording-key":
    case "teams/personal/recording-key":
      return {
        key: empty
          ? null
          : named("RecordingKey", { generation: 1, created_at: ago(9 * day), reset_public_key: "cms=" }),
        ...(empty ? {} : { my_key: { generation: 1, sealed: "c2s=" } }),
        viewers: [
          { account_id: me.id, sharing_public_key: "cGs=", has_grant: true },
          ...(path.includes("acme") ? [{ account_id: "acc_1", has_grant: false }] : []),
        ],
      }
    case "teams/acme/config-repositories":
      return {
        items: empty
          ? []
          : [
              ["101", "acme/dotfiles", "Ana Kovač", 40, "connected", 4],
              ["102", "acme/server-config", "Ben Osei", 12, "ended", 1],
              ["git_1", "on-site", "Ben Osei", 3, "connected", 2],
            ].map(([repository_id, display_name, connected_by, age, state, machine_count]) =>
              named("TeamConfigRepository", {
                provider: repository_id === "git_1" ? "git" : "github",
                repository_id,
                display_name,
                url:
                  repository_id === "git_1"
                    ? "ssh://git@git.example.test/ops/on-site.git"
                    : `https://github.example.test/${display_name}.git`,
                default_branch: "main",
                connected_by,
                connected_at: ago(age * day),
                state,
                access_token: false,
                machine_count,
              }),
            ),
      }
    case "teams/acme/agents":
      return paged(empty ? [] : teamAgents, url)
    case "teams/acme/bucket":
      return null
    case "teams/acme/identity/log":
      return {
        items: [
          {
            at: ago(hour),
            source: "directory",
            action: "user_created",
            subject: "ana@example.test",
            ok: true,
            answer: "",
          },
          {
            at: ago(2 * hour),
            source: "directory",
            action: "user_deactivated",
            subject: "ben@example.test",
            ok: true,
            answer: "",
          },
          {
            at: ago(3 * hour),
            source: "directory",
            action: "group_changed",
            subject: "Engineering",
            ok: true,
            answer: "",
          },
          {
            at: ago(26 * hour),
            source: "sign_in",
            action: "sign_in",
            subject: "carol@other.test",
            ok: false,
            answer: "this address is not in one of the team's domains",
          },
        ],
      }
    case "teams/acme/identity":
      return named("TeamIdentityStatus", {
        organization: true,
        can_manage: true,
        can_map_admins: true,
        setup_link: null,
        paid: true,
        saml_addon: true,
        sso: {
          required: false,
          jit: true,
          session_seconds: 86400,
          session_min_seconds: 3600,
          session_max_seconds: 2592000,
          exempt: [me.id],
          exempt_max: 3,
          kind: "saml",
          allow_private_accounts: false,
          oidc: null,
          oidc_untested: null,
          callback_url: "https://console.example.test/login/team/acme/callback",
          sign_out_url: "https://api.example.test/v1/auth/teams/acme/sign-out",
          sign_in_url: "https://console.example.test/login/team/acme",
          connections: [{ id: "c1", type: "OktaSAML", state: "active", name: "Okta" }],
          domains: [
            { domain: "example.test", state: "verified" },
            { domain: "acme.test", state: "pending" },
          ],
        },
        directory: {
          enabled: true,
          source: "scim",
          google: null,
          tested: null,
          base_url: "https://api.example.test/scim/v2",
          others_made: [],
          tokens: [{ id: "sct_1", created_at: ago(40 * 24 * hour), last_used_at: ago(hour) }],
          users: 42,
          groups: [
            { id: "g1", name: "Engineering", role: "member", members: 31 },
            { id: "g2", name: "Platform", role: "admin", members: 4 },
          ],
          mapped_only: false,
          synced_at: ago(hour),
        },
      })
    case "workspaces/personal/tags":
      return { tags: [{ name: "tag:prod", machines: [phone.id] }], can_edit: "all", policy_version: 3 }
    case "workspaces/acme/policy":
    case "workspaces/personal/policy":
      {
        const asked = url.searchParams.get("version")
        if (asked)
          return {
            ...policyView(path.split("/")[1], asked === "2" ? earlierPolicy : defaultPolicy),
            version: Number(asked),
          }
      }
      return policyView(path.split("/")[1], state.policy[path.split("/")[1]])
    case "workspaces/acme/policy/versions":
    case "workspaces/personal/policy/versions":
      return { items: versionRows, total: versionRows.length, next_cursor: "" }
  }
  if ((m = path.match(/^teams\/(platform|design|full|old)(\/machines)?$/)))
    return m[2] ? { items: sharedInto(m[1]), next_cursor: "", total: sharedInto(m[1]).length } : otherTeam(m[1])
  if (path.startsWith("teams/bank"))
    return {
      refused: 403,
      code: "team_sso_required",
      message: "This team requires signing in through your company's SSO.",
    }
  if ((m = path.match(/^machines\/([^/]+)$/))) {
    const found = own.find((row) => row.id === m[1])
    return (
      found && {
        ...found,
        ...(many && { alias: longName(found.alias, 1) }),
        shared: state.shares.some((s) => s.machine === m[1] && !s.pending),
      }
    )
  }
  if ((m = path.match(/^machines\/([^/]+)\/browser-ticket$/))) return machineTicket(m[1])
  if (path.match(/^machines\/[^/]+\/config-assignment\/warning$/))
    return {
      ...answerFor(path),
      revision: "warning_1",
      text: "Anyone who can open this repository can read the synced files, old versions included.",
    }
  if ((m = path.match(/^machines\/([^/]+)\/config-rule$/)))
    return m[1] === longMachine || m[1] === "m2" || m[1] === "m4"
      ? {
          matched: true,
          team_id: "acme",
          target: "machine:*",
          repository: "acme/server-config",
          branch: "main",
          state: "connected",
          start: "automatic",
          allow_other_repository: false,
          read_only: true,
        }
      : { ...answerFor(path), matched: false }
  if ((m = path.match(/^teams\/(personal|acme)\/recordings$/))) {
    const kind = url.searchParams.get("kind")
    const deleted = url.searchParams.get("deleted") === "true"
    const rows = pick(recordings, big?.recordings ?? manyRecordings, (row) => row.machine_id).filter(
      (row) => (!kind || row.kind === kind) && (row.state === "deleted") === deleted,
    )
    return {
      ...paged(rows, url),
      team_id: m[1] === "personal" ? `personal:${me.id}` : m[1],
      viewer_key: { generation: 1, sealed: "c2VhbGVk" },
      chain: [],
    }
  }
  if ((m = path.match(/^recordings\/(rec_\d+)\/share$/))) {
    const listed = recordings.find((row) => row.id === m[1])
    if (!(m[1] in state.recordingShares))
      state.recordingShares[m[1]] = listed?.share ? recordingShare(listed.share.audience) : null
    return named("RecordingShareState", {
      share: state.recordingShares[m[1]],
      public_refused: url.searchParams.get("plan") === "free" ? "plan" : "",
      emails_refused: "",
      team_id: m[1] === "rec_3" ? `personal:${me.id}` : "acme",
      key_generation: 1,
      key_sealed: "c2VhbGVk",
      name_sealed: "c2VhbGVk",
      command_sealed: null,
      viewer_key: { generation: 1, sealed: "c2VhbGVk" },
      chain: [],
    })
  }
  if (path === "regions/own")
    return {
      default_hostname: scenario === "own" ? "203.0.113.7" : "eu.tunnel.example.test",
      regions:
        scenario !== "own"
          ? []
          : [
              { id: "reg_ams", name: "Amsterdam", hostname: "203.0.113.7", online: true, primary: true },
              {
                id: "reg_del",
                name: "Delhi",
                hostname: "2001:db8:85a3:8d3:1319:8a2e:370:7348",
                online: true,
                primary: false,
              },
            ],
    }
  if ((m = path.match(/^tunnels\/(?:[^/]+\/)?subdomain-availability$/))) {
    const subdomain = url.searchParams.get("subdomain")
    const taken = [...tunnels, ...state.temporaries].some((row) =>
      row.stable_endpoint.replace("https://", "").startsWith(`${subdomain}.`),
    )
    // A name alone is asked for with the domain a new tunnel's address will be under.
    const fresh = path === "tunnels/subdomain-availability" && scenario !== "own" && { domain: "tunnel.example.test" }
    if (subdomain === "") return { subdomain, available: true, ...fresh }
    if (subdomain === "www")
      return { subdomain, available: false, reason: "reserved", message: "This name is reserved.", ...fresh }
    if (taken) return { subdomain, available: false, reason: "taken", message: "This name is already taken.", ...fresh }
    return { subdomain, available: true, ...fresh }
  }
  if ((m = path.match(/^tunnels\/([^/]+)$/)))
    return one(
      [
        ...tunnels,
        ...state.temporaries,
        sharedFile,
        ...endedTemporaries,
        endedLasting,
        ...manyTunnels,
        ...manyTemporaries,
      ].find((row) => row.id === m[1]),
    )
  if ((m = path.match(/^tunnels\/([^/]+)\/routes$/))) {
    const leased = [...state.temporaries, sharedFile].find((row) => row.id === m[1] && row.lease.state !== "stopped")
    return {
      items: leased ? [leasedRoute(leased)] : routes.filter((row) => row.tunnel_id === m[1]),
      next_cursor: "",
      total: 2,
    }
  }
  if ((m = path.match(/^tunnels\/([^/]+)\/domains$/)))
    return paged(
      routeDomains.filter((row) => row.tunnel_id === m[1]),
      url,
    )
  if (/^machines\/[^/]+\/network-latency$/.test(path)) return { items: many ? latencies : [] }
  if ((m = path.match(/^tunnels\/([^/]+)\/status$/)))
    return named("TunnelHealth", {
      overall_code: m[1] === "tunnel_t3" ? "origin_unreachable" : "ready",
      summary: "Nothing answers on localhost:3000.",
      repair_action: `Start the service on ${realName}, or change where the tunnel sends traffic.`,
    })
  // What the one who asks can do, without a question about somebody else.
  if (path.endsWith("/policy/explain"))
    return named("PolicyExplanation", {
      what_can: [
        ["machine:homelab", "terminal"],
        ["machine:homelab", "managed_ssh"],
        ["machine:build-runner", "terminal"],
        // Longer than any fixed number of remembered rows, and one far down that takes several lines.
        ...[1, 2, 3, 4, 5, 6].map((n) => [`machine:worker-${n}`, "terminal"]),
        ...[
          "terminal",
          "exec",
          "managed_ssh",
          "files",
          "tunnel_manage",
          "private_access",
          "inspect",
          "replay",
          "record",
        ].map((action) => ["machine:worker-7", action]),
        ["machine:worker-8", "terminal"],
      ].map(([target, action]) => ({ subject: "user:ana@example.test", target, action, reason: "rule" })),
    })
  if (path.endsWith("/policy/validate")) return named("PolicyValidation", { valid: true })
  if (path.endsWith("/content")) return {}
  if (path.endsWith("/ip-rules")) return state.rules[path] ?? { allow: [], deny: [], notes: [] }
  if (path.endsWith("/access-keys")) return { items: state.keys }
  if ((m = path.match(/^browser-access\/policies\/tunnel\/([^/]+)$/)))
    return named("BrowserViewerPolicy", state.viewers[m[1]] ?? { configured: false, generation: 0 })
  if ((m = path.match(/^terminal-sessions\/([^/]+)\/sharing$/))) {
    const found = [...openTerminals, ...closedTerminals].find((row) => row.id === m[1])
    return (
      found && {
        ...found,
        people: [
          { account_id: me.id, kind: "member", display_name: "Ana Kovač", email: me.email },
          { account_id: "acc_1", kind: "member", display_name: "Ben Osei", email: "ben@example.test" },
        ],
      }
    )
  }
  if (path.match(/^terminal-sessions\/[^/]+\/browser-access-policy$/))
    return named("TerminalBrowserAccessPolicy", {
      audience: "owner",
      allowed_emails: [],
      interactive_emails: [],
      generation: 1,
    })
  if (path.match(/^terminal-sessions\/[^/]+\/code-access$/))
    return named("TerminalCodeAccess", {
      enabled: true,
      role: "viewer",
      generation: 1,
      expires_at: ahead(7 * hour),
      guests: [],
      code: "481 902",
    })
  if ((m = path.match(/^auth\/device\/requests\/([^/]+)(\/(approve|deny))?$/)))
    return m[1] === "EXPIRED"
      ? { refused: 410 }
      : {
          user_code: m[1],
          state: m[3] === "approve" ? "approved" : m[3] === "deny" ? "denied" : "pending",
          client_label: "homelab",
          os: "Linux",
          enroll: true,
          workspace_id: "personal",
          requested_workspace: "personal",
          admission: "active",
          account: { id: me.id, email: me.email },
          expires_at: ahead(9 * minute),
          created_at: ago(minute),
        }
  if ((m = path.match(/^machine-enrollments\/([^/]+)$/)))
    return named("MachineEnrollment", {
      id: m[1],
      operation_id: "op_enr_stub",
      state: "awaiting_bootstrap",
      generation: 1,
      expires_at: ahead(15 * minute),
      created_at: ago(minute),
      updated_at: ago(minute),
    })
  return wrote ? {} : answerFor(path)
}

const state = {
  temporaries: [...temporaries],
  keys: [
    {
      id: "accesskey_1",
      name: "GitHub webhook",
      created_at: "2026-12-01T09:00:00Z",
      last_used_at: new Date(Date.now() - 4 * 60_000).toISOString(),
    },
    { id: "accesskey_2", name: "Nightly report", created_at: "2026-12-18T09:00:00Z" },
  ],
  rules: {},
  viewers: {}, // the one list of people of a tunnel, by its id
  recordingShares: {},
  policy: {},
  shares: ["m1", "m2", longMachine].map((machine) => ({ team: "acme", machine })),
  teamSyncRequests: [
    named("ConfigTeamSyncRequest", {
      machine_id: "m2",
      machine_name: "macbook",
      team_id: "acme",
      team_name: "Acme",
      repository_id: "repo_team_1",
      repository_name: "acme/server-config",
      branch: "main",
      changed: false,
      replaces: { repository_id: "repo_1", name: "ana/dotfiles", branch: "main" },
    }),
  ],
}
const cidr = (entry) => (entry.includes("/") ? entry : `${entry}/32`)

/** What a page's own actions change, kept in memory: the check scripts read it back. Undefined: not a known write. */
function change(method, path, body) {
  let m
  if (method === "POST" && path === "machine-enrollments") {
    return named("MachineEnrollmentStart", {
      id: "enr_stub",
      operation_id: "op_enr_stub",
      state: "awaiting_bootstrap",
      generation: 1,
      bootstrap_token: "stub-token",
      bootstrap_command: "curl -fsSL https://get.example.test | PB_TOKEN='stub-token' sh",
      server_url: "https://api.example.test",
      expires_at: ahead(15 * minute),
      created_at: new Date().toISOString(),
      updated_at: new Date().toISOString(),
    })
  }
  if (method === "POST" && path.match(/^machine-enrollments\/[^/]+\/cancel$/)) return {}
  if (method === "POST" && path === "tunnels" && body.lease) {
    const created = temporary(`new${state.temporaries.length}`, `fresh-breeze-${state.temporaries.length}`, {
      created_by_host_id: body.lease.owner_machine_id,
      target: { scheme: body.origin.scheme, address: body.origin.address },
      access_mode: body.access_mode,
      expires_at: body.expires_at,
      created_at: new Date().toISOString(),
    })
    state.temporaries = [created, ...state.temporaries]
    state.lastTemporary = body
    return created
  }
  if (method === "POST" && path === "terminal-sessions/details") {
    const asked = [...openTerminals, ...manyTerminals].filter(
      (row) => body.session_ids.includes(row.id) && row.target.status === "online",
    )
    const grant = (machine_id) => ({
      machine_id,
      session_ids: asked.filter((row) => row.target.machine_id === machine_id).map((row) => row.id),
      credential: `grant ${machine_id}`,
      expires_at: ahead(minute),
      environment_id: "env_1",
      machine_generation: 1,
      access_session_id: "access_1",
    })
    return { grants: [...new Set(asked.map((row) => row.target.machine_id))].map(grant) }
  }
  if (method === "POST" && (m = path.match(/^tunnels\/([^/]+)\/make-permanent$/))) {
    const row = [...state.temporaries, sharedFile].find((each) => each.id === m[1])
    if (!row || stopped(row))
      return { refused: 409, code: "tunnel_ended", message: "This tunnel has ended. Start a new one." }
    if (row.target.scheme === "file")
      return { refused: 409, code: "tunnel_not_permanent", message: "A shared file can't be made permanent." }
    if (tunnels.some((each) => each.name === body.name))
      return {
        refused: 409,
        code: "tunnel_name_conflict",
        message: "A tunnel with this name already exists in the account.",
      }
    if (body.name === "over-limit")
      return {
        refused: 409,
        code: "tunnel_limit_reached",
        message:
          "This workspace has reached its plan's limit of 5 active tunnels. Stop one you no longer need, or upgrade your plan.",
      }
    const made = { ...row, name: body.name, expires_at: null, lease: undefined, domains: undefined }
    tunnels.unshift(made)
    routes.push(leasedRoute(row))
    state.temporaries = state.temporaries.filter((each) => each !== row)
    return made
  }
  if (method === "DELETE" && (m = path.match(/^tunnels\/[^/]+\/domains\/([^/]+)$/)))
    return routeDomains.splice(
      routeDomains.findIndex((row) => row.id === m[1]),
      1,
    )[0]
  if (method === "POST" && (m = path.match(/^tunnels\/([^/]+)\/domains$/))) {
    if (body.hostname.startsWith("taken."))
      return { refused: 409, code: "domain_conflict", message: `${body.hostname} is used by another tunnel.` }
    if (["tcp", "udp"].includes(routes.find((row) => row.id === body.route_id)?.protocol))
      return { refused: 400, code: "hostname_not_available", message: "A TCP or UDP tunnel has no custom name." }
    routeDomains.push(
      named("TunnelDomain", {
        id: `d${routeDomains.length + 1}`,
        tunnel_id: m[1],
        route_id: body.route_id,
        hostname: body.hostname,
        match_type: "exact",
        state: "ready",
        etag: '"1"',
      }),
    )
    return routeDomains.at(-1)
  }
  if (method === "POST" && (m = path.match(/^machines\/([^/]+)\/terminal-sessions$/))) {
    const at = new Date().toISOString()
    openTerminals.unshift(
      terminal(`new${openTerminals.length}`, `Terminal ${openTerminals.length + 1}`, {
        named: false,
        machine_id: m[1],
        state: "unavailable",
        created_at: at,
        updated_at: at,
        is_default: false,
      }),
    )
    return openTerminals[0]
  }
  if (method === "POST" && path === "me/activity") return {}
  if (method === "PATCH" && path === "me/preferences") return Object.assign(preferences, body)
  if (method === "POST" && (m = path.match(/^machines\/([^/]+)\/tunnels$/))) {
    if (tunnels.some((row) => row.name === body.name))
      return {
        refused: 409,
        code: "tunnel_name_conflict",
        message: "A tunnel with this name already exists in the account.",
      }
    const scheme = body.origin.scheme
    const udp = scheme === "udp"
    // Every port of a region is under the region's one name (<region>.<own domain> on own nodes).
    if ("own_domain" in body) return { refused: 400, code: "invalid_request", message: "Unknown field own_domain." }
    if ((body.origin.scheme === "tcp" || body.origin.scheme === "udp") && body.origin.address.endsWith(":25573"))
      return {
        refused: 409,
        code: "tunnel_domain_required",
        message: "TCP and UDP tunnels on your own nodes need a domain of your own. Add one on the Domains page first.",
      }
    const region = { reg_ams: "ams.apps.example.test", reg_del: "del.apps.example.test" }[body.region]
    const host = region ?? `${scheme === "http" ? (body.subdomain ?? "calm-river-4821") : "eu"}.tunnel.example.test`
    if ((udp || body.udp_origin) && body.origin.address.endsWith(":53") && !body.origin.acknowledge_abuse_risk)
      return {
        refused: 409,
        code: "confirm_abused_service",
        message:
          "Local port 53 on your machine is usually DNS, a service that is often abused to flood other people. Share it only if you mean to.",
      }
    const open = (udp || scheme === "tcp") && body.access_mode === "public"
    const created = tunnel(`new${tunnels.length}`, body.name, {
      access_mode: body.access_mode,
      created_by_host_id: m[1],
      summary_code: "pending",
      created_at: new Date().toISOString(),
      expires_at: body.expires_at ?? null,
      target: { scheme, address: body.origin.address },
      protocols: body.udp_origin ? ["tcp", "udp"] : [scheme],
      route_count: body.udp_origin ? 2 : 1,
      stable_endpoint: open ? `${host}:24567` : `https://${host}`,
    })
    tunnels.unshift(created)
    routes.push(
      route(
        `r_${created.id}`,
        scheme === "tcp" && !open
          ? { type: "catch_all" }
          : { type: "managed_exact", hostname: host.replace(/[[\]]/g, "") },
        {
          tunnel_id: created.id,
          protocol: udp ? "udp" : scheme === "tcp" ? (open ? "tcp" : "tcp_private") : "http",
          origin: body.origin,
          ...(udp && { public_udp_port: 24567 }),
          ...(scheme === "tcp" && open && { public_tcp_port: 24567 }),
        },
      ),
    )
    if (body.udp_origin)
      routes.push(
        route(
          `u_${created.id}`,
          { type: "managed_exact", hostname: host.replace(/[[\]]/g, "") },
          { tunnel_id: created.id, protocol: "udp", origin: body.udp_origin, public_udp_port: 24567 },
        ),
      )
    setTimeout(() => (created.summary_code = "ready"), 1500)
    return created
  }
  if ((m = path.match(/^tunnels\/([^/]+?)(?:\/(pause|resume))?$/))) {
    const row = [...tunnels, ...state.temporaries].find((each) => each.id === m[1])
    if (method === "PATCH") {
      // Naming who can open it ends its list of people, as the server does.
      if (body.access_mode) {
        delete state.viewers[m[1]]
        delete row.allowed_viewers
      }
      return Object.assign(row, body)
    }
    if (method === "DELETE" && row?.lease)
      return Object.assign(row, {
        stable_endpoint: "",
        summary_code: "stopped",
        lease: { ...row.lease, state: "stopped", endpoint_state: "ended" },
      })
    if (method === "POST") return Object.assign(row, { desired_state: m[2] === "pause" ? "paused" : "active" })
  }
  if ((m = path.match(/^tunnels\/([^/]+)\/routes(?:\/([^/]+))?$/))) {
    const at = routes.findIndex((row) => row.id === m[2])
    if (method === "POST") {
      const port = ["tcp", "udp"].includes(body.protocol) && {
        host_match: { type: "managed_exact", hostname: "eu.tunnel.example.test" },
        [`public_${body.protocol}_port`]: 24570,
      }
      routes.push(route(`r${Date.now()}_${routes.length}`, body.host_match, { ...body, tunnel_id: m[1], ...port }))
      return routes.at(-1)
    }
    if (method === "PATCH") return Object.assign(routes[at], body)
    if (method === "DELETE") return routes.splice(at, 1)[0]
  }
  if (method === "PUT" && (m = path.match(/^browser-access\/policies\/tunnel\/([^/]+)$/))) {
    const { audience, allowed_emails = [], expected_generation } = body
    const row = [...tunnels, ...state.temporaries].find((each) => each.id === m[1])
    row.allowed_viewers = allowed_emails.length
    return named(
      "BrowserViewerPolicy",
      (state.viewers[m[1]] = { configured: true, generation: expected_generation + 1, audience, allowed_emails }),
    )
  }
  if (method === "POST" && path.endsWith("/access-keys")) {
    if (state.keys.some((key) => key.name === body.name))
      return {
        refused: 409,
        code: "access_key_name_taken",
        message: "This tunnel already has an access key with this name.",
      }
    const key = { id: `accesskey_${Date.now()}`, name: body.name, created_at: new Date().toISOString() }
    state.keys.push(key)
    return { ...key, secret: "pbk_" + "fixture".repeat(6) }
  }
  if (method === "DELETE" && (m = path.match(/\/access-keys\/([^/]+)$/))) {
    state.keys = state.keys.filter((key) => key.id !== m[1])
    return {}
  }
  if (method === "PUT" && path.endsWith("/ip-rules")) {
    const bad = [...body.allow, ...body.deny].find((entry) => !/^[\d.]+(\/\d+)?$/.test(entry))
    if (bad) return { refused: 400, code: "invalid_argument", message: `“${bad}” is not an IP address or range.` }
    return (state.rules[path] = {
      allow: body.allow.map(cidr),
      deny: body.deny.map(cidr),
      notes: body.allow.length ? ["Visitors who arrive over IPv6 are refused."] : [],
    })
  }
  // A visitor's page: rsh_people asks for sign-in, rsh_other is for somebody else, rsh_offline's machine is off.
  if ((m = path.match(/^recording-shares\/(rsh_\w+)\/open$/))) {
    const no = { rsh_people: [401, "sign_in"], rsh_other: [403, "not_allowed"], rsh_gone: [404, "ended"] }[m[1]]
    if (no) return { refused: no[0], code: `recording_share_${no[1]}`, message: "No." }
    if (body.source && m[1] === "rsh_offline")
      return { refused: 409, code: "recording_not_archived", message: "No copy." }
    return {
      recording_id: "rec_2",
      key_generation: 1,
      key_sealed: "c2VhbGVk",
      name_sealed: "c2VhbGVk",
      kind: "terminal",
      started_at: ago(3 * hour),
      ended_at: ago(3 * hour - 95_000),
      archived: m[1] !== "rsh_offline",
      ...(body.source && { segments: [{ url: "https://bucket.example.test/segment", headers: {} }], final: true }),
    }
  }
  if ((m = path.match(/^recordings\/(rec_\d+)\/share$/))) {
    if (method === "DELETE") {
      state.recordingShares[m[1]] = null
      return { stopped: true }
    }
    const ends =
      body.ttl_seconds === undefined ? {} : { expires_at: body.ttl_seconds ? ago(-body.ttl_seconds * 1000) : null }
    return (state.recordingShares[m[1]] = {
      ...(state.recordingShares[m[1]] ?? recordingShare(body.audience)),
      ...(body.audience && { audience: body.audience, allowed_emails: body.allowed_emails ?? [] }),
      ...ends,
    })
  }
  if ((m = path.match(/^workspaces\/([^/]+)\/policy$/)) && method === "PUT")
    return policyView(m[1], (state.policy[m[1]] = body.policy))
  if (
    method === "POST" &&
    (m = path.match(/^teams\/([^/]+)\/machines$/)) &&
    ["share", "unshare"].includes(body.action)
  ) {
    if (m[1] === "full")
      return {
        refused: 409,
        code: "team_limit",
        message: "Team limit reached: 100 of 100 machines. Remove one the team no longer uses before retrying.",
      }
    state.shares = state.shares.filter((s) => s.team !== m[1] || s.machine !== body.machine_id)
    if (body.action === "share")
      state.shares.push({ team: m[1], machine: body.machine_id, pending: m[1] === "platform" })
    return m[1] === "acme" ? team : otherTeam(m[1])
  }
  if (method === "POST" && path === "teams/acme/machine-access") return team
  if (method === "POST" && path === "teams/acme/actions") {
    const { action, name } = body
    if (action === "rename") team.display_name = team.name = name
    return team
  }
  if (method === "PUT" && (m = path.match(/^machines\/([^/]+)\/config-assignment\/team-request$/))) {
    const index = state.teamSyncRequests.findIndex((each) => each.machine_id === m[1])
    if (index < 0 || state.teamSyncRequests[index].repository_id !== body.repository_id)
      return { refused: 409, code: "config_team_request_changed", message: "This request changed. Check it again." }
    state.teamSyncRequests.splice(index, 1)
    return { noContent: true }
  }
}
const essential = /^(me|workspaces|auth\/csrf|client-configuration|announcements|billing\/)/

export const server = createServer((request, response) => {
  let raw = ""
  request.on("data", (chunk) => (raw += chunk))
  request.on("end", () => {
    const url = new URL(request.url, "http://stub")
    const path = decodeURIComponent(url.pathname.replace(/^\/v1\//, ""))
    const scenario = request.headers.cookie?.match(/pb-dev-session=([a-z]+)/)?.[1] ?? "rows"
    const teamEmpty = request.headers.cookie?.includes("pb-stub=teamnomachines")
    const selfhosted = request.headers.cookie?.includes("pb-stub=selfhost")
    const mail = !request.headers.cookie?.includes("pb-stub=selfhost-nomail")
    const send = (status, body, headers = {}) => {
      // A server without plans pauses nothing for one.
      if (selfhosted && Array.isArray(body?.data?.items))
        body.data.items = body.data.items.map((row) =>
          row.paused_by_plan
            ? { ...row, paused_by_plan: false }
            : row.access_token === false
              ? { ...row, access_token: row.provider === "github" }
              : row,
        )
      response.writeHead(status, { "content-type": "application/json", "cache-control": "no-store", ...headers })
      // The billing role exists only where plans are sold.
      const text = JSON.stringify(body)
      response.end(selfhosted ? text.replaceAll('"role":"billing"', '"role":"auditor"') : text)
    }
    const wrote = request.method !== "GET"
    if (selfhosted) {
      const own = selfhost(request.method, path, raw ? JSON.parse(raw) : {}, mail, me.id)
      if (path === "auth/methods" && request.headers.cookie.includes("pb-stub=selfhost-nofactor"))
        own.second_factor.on = false
      if (path === "github/status" && request.headers.cookie.includes("pb-stub=selfhost-nogithub"))
        return send(200, { data: github() })
      const newApp = request.headers.cookie.includes("pb-stub=selfhost-newapp")
      if (newApp && !wrote && signInChanged[path]) return send(200, { data: signInChanged[path] })
      if (own?.refused) return send(own.refused, { error: { code: own.code, message: own.message } })
      if (own !== undefined) return send(200, complete(schemaOf(path, request.method.toLowerCase()), { data: own }))
      // What such a server does not sell it does not have.
      if (path.startsWith("billing/"))
        return send(404, { error: { code: "not_on_this_server", message: "This server does not have this." } })
      if (path === "client-configuration")
        return send(
          200,
          complete(schemaOf(path), {
            data: {
              ...answer(path, url, scenario, wrote),
              usage_statistics: undefined,
              features: selfhostFeatures
                .filter((name) => mail || name !== "mail")
                .map((name) => (newApp && name === "github_token" ? "github" : name)),
            },
          }),
        )
    }
    if (scenario === "slow" && !essential.test(path)) return
    if (scenario === "failing" && !essential.test(path))
      return send(503, {
        error: { code: "internal_error", message: "Paperboat hit a problem. Try again in a moment." },
      })
    if (scenario === "member" && !wrote && /^workspaces\/[^/]+\/policy$/.test(path))
      return send(403, {
        error: { code: "policy_read_forbidden", message: "Only owners, admins and auditors can see the policy." },
      })
    if (wrote) {
      const changed = change(request.method, path, raw ? JSON.parse(raw) : {})
      if (changed?.refused) return send(changed.refused, { error: { code: changed.code, message: changed.message } })
      if (changed?.noContent) {
        response.writeHead(204, { "cache-control": "no-store" })
        return response.end()
      }
      if (changed) return send(200, complete(schemaOf(path, request.method.toLowerCase()), { data: changed }))
    }
    if (path === "stub/last-temporary") return send(200, { data: state.lastTemporary ?? null })
    const workspace = request.headers.cookie?.match(/pb-workspace=([^;]+)/)?.[1] ?? "personal"
    const plain = answer(path, url, scenario, wrote, workspace, teamEmpty)
    // pb-stub=teamprivate: Acme allows private access.
    if (plain && path === "teams/acme" && request.headers.cookie?.includes("pb-stub=teamprivate"))
      return send(200, { data: { ...plain, allow_private_access: true } })
    if (plain && path === "workspaces/acme/policy" && request.headers.cookie?.includes("pb-stub=newrules"))
      return send(200, { data: policyView("acme", newRulesPolicy) })
    // pb-stub=maintainer: the team's machines, for somebody with only the policy action machine_manage.
    if (plain && /^machines(\/[^/]+)?$/.test(path) && request.headers.cookie?.includes("pb-stub=maintainer")) {
      const looksAfter = (row) => ({
        ...row,
        ownership: "team",
        owner_team_id: "acme",
        can_manage: false,
        can_maintain: true,
      })
      const seen = plain.items ? { ...plain, items: plain.items.map(looksAfter) } : looksAfter(plain)
      return send(200, complete(schemaOf(path), { data: seen }))
    }
    const data =
      plain && !wrote && teamRoles.includes(scenario) && workspace !== "personal"
        ? asRole(scenario, path, plain)
        : plain
    if (data?.refused)
      return send(data.refused, {
        error: { code: data.code ?? "expired", message: data.message ?? "This code expired." },
      })
    if (data === null && path === "teams/acme/bucket") return send(200, { data })
    if (data === undefined || data === null) return send(404, { error: { code: "not_found", message: "Not found." } })
    send(200, wrote ? { data } : complete(schemaOf(path), { data }), { etag: '"1"' })
  })
})
if (process.argv[1]?.endsWith("pages-stub.mjs"))
  server.listen(Number(process.env.STUB_PORT ?? 4171), "127.0.0.1", () => console.log("pages stub ready"))
