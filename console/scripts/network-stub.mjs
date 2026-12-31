// A stateful stub control plane for the Network browser checks, and the console started against it.
// Exports startNetworkStub(): { origin, apiOrigin, state, stop }. Nothing real is read or sent.
//   - Services: ports, hosts and a subnet with its hosts, the listening ports, a scan, wake, the exit node
//     (state.services, .hosts, .listening, .scan, .exit).
//   - Network: your regions (home-lab with 2 servers, office empty), Paperboat's regions (so a check can
//     see they are not shown), the workspace's pair, pools, domains, one managed machine with its front desk.
//   - Everything else a page reads is answered from the OpenAPI response schemas (required fields filled with samples).
// usage: see run-network-checks.mjs. PW_CHROMIUM is not needed here; the console is `next dev` from this checkout.
import { createServer } from "node:http"
import { spawn } from "node:child_process"
import { createServer as net } from "node:net"
import { readFileSync } from "node:fs"
import { fileURLToPath } from "node:url"

const consoleDir = fileURLToPath(new URL("..", import.meta.url))
const spec = JSON.parse(readFileSync(new URL("../../server/docs/openapi.json", import.meta.url), "utf8"))
const iso = (ago = 0) => new Date(Date.now() - ago).toISOString()
/** One moment for the whole run: made per request, its minute could change between two reads of a page (check-skeletons). */
const yesterday = iso(86_400_000)

const deref = (schema) => (schema?.$ref ? deref(spec.components.schemas[schema.$ref.split("/").pop()]) : schema)
function sample(schema, depth = 0) {
  schema = deref(schema)
  if (!schema || depth > 6) return null
  if (schema.allOf) {
    const { allOf, ...own } = schema
    return Object.assign({}, sample(own, depth), ...allOf.map((part) => sample(part, depth + 1)))
  }
  if (schema.oneOf || schema.anyOf) return sample((schema.oneOf ?? schema.anyOf)[0], depth + 1)
  if ("const" in schema) return schema.const
  if (schema.enum) return schema.enum[0]
  switch (schema.type) {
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
      return schema.format === "date-time" ? iso() : ""
    default:
      return null
  }
}
const templates = Object.entries(spec.paths).map(([path, item]) => ({
  re: new RegExp(`^${path.replace(/\{[^}]+\}/g, "[^/]+")}$`),
  schema: item.get?.responses?.["200"]?.content?.["application/json"]?.schema,
}))
const answerFor = (path) => {
  const hit = templates.find((t) => t.re.test(`/v1/${path}`) && t.schema)
  const body = hit && sample(hit.schema)
  return body && "data" in body ? body.data : body
}
/** The sample for a schema with the given fields laid over it. */
const filled = (path, fields) => ({ ...answerFor(path), ...fields })

const domain = "boats.example.test"
const ana = { id: "usr_1", display_name: "Ana" }
const service = (id, name, kind, over = {}) => ({
  workspace: "personal",
  id,
  machine_id: "m1",
  machine_alias: "homelab",
  name,
  kind,
  scope: "machine",
  ports_checking: false,
  created_by: ana,
  created_at: iso(86_400_000),
  can_manage: true,
  can_maintain: true,
  reachable_by_you: true,
  ...over,
})
const subnetHost = (n, name, ports) => ({
  ip: `192.168.1.${n}`,
  address: `127.100.128.${n}`,
  ports,
  ...(name && { name }),
  ports_checking: false,
})
const neighbor = (n, names, vendor, mdns = []) => ({
  ip: `192.168.1.${n}`,
  mac: `00:11:22:33:44:${String(n).padStart(2, "0")}`,
  ...(vendor && { vendor }),
  name: names[0] ?? (vendor ? `${vendor} device` : "Network device"),
  names,
  sources: mdns.length ? ["arp", "mdns"] : ["arp"],
  mdns_services: mdns.map(([type, port]) => ({ type, port })),
  last_seen: iso(30_000),
})

const page = (total = 0) => ({ limit: 50, offset: 0, total, next_offset: null })
const managed = [
  { id: "fsn1", name: "Falkenstein", status: "ready" },
  { id: "hel1", name: "Helsinki", status: "ready" },
]
const role = { on: true, ready: true }
const server = (id, name, address, over = {}) => ({
  server_id: `srv_${id}`,
  id,
  name,
  region: "home-lab",
  address,
  created_at: iso(86_400_000),
  last_seen_at: iso(20_000),
  paired: true,
  version: "1.4.2",
  tunnels: role,
  relay: role,
  ports: { rules: [], checked_at: iso(60_000), checking: false },
  ...over,
})

export async function startNetworkStub() {
  const state = {
    servers: [
      server("fra-1", "Frankfurt", "203.0.113.7"),
      server("ams-1", "Amsterdam", "203.0.113.8", { version: "1.4.1", update_available: "1.4.2" }),
    ],
    services: [
      service("svc1", "jellyfin", "port", { port: 8096 }),
      service("svc2", "nas", "host", {
        target: "192.168.1.20",
        ports: [22, 80, 445, 5432],
        address: "127.100.128.7",
        mac: "00:11:22:33:44:20",
      }),
      service("svc3", "office", "subnet", { target: "192.168.1.0/24", ports: [] }),
      service("svc4", "grafana", "port", {
        port: 3000,
        scope: "all_machines",
        machine_id: undefined,
        machine_alias: undefined,
        reachable_by_you: false,
      }),
      service("svc5", "notes", "port", { port: 8080, scope: "top_level" }),
      service("svc6", "db", "host", {
        workspace: "acme",
        target: "10.0.0.5",
        ports: [5432],
        address: "127.100.129.2",
        created_by: { id: "usr_2", display_name: "Bo" },
        reachable_by_you: false,
      }),
      service("svc7", "box", "host", {
        machine_id: "m2",
        machine_alias: "victus",
        target: "192.168.2.15",
        ports: [8080],
        address: "127.100.128.15",
      }),
    ],
    hosts: [
      subnetHost(20, "nas", [22, 80, 445]),
      subnetHost(31, "Office Printer", [631, 9100]),
      subnetHost(50, "Raspberry Pi device", [22]),
      subnetHost(64, "raspberrypi", [22, 8123]),
    ],
    neighbors: [
      neighbor(20, ["nas"], "Synology", [
        ["_ssh._tcp", 22],
        ["_smb._tcp", 445],
      ]),
      neighbor(31, ["Office Printer"], "Brother", [["_ipp._tcp", 631]]),
      neighbor(50, [], "Raspberry Pi"),
      neighbor(77, []),
    ],
    scan: { state: "idle" },
    // What homelab says is listening on it.
    listening: [3000, 5432, 8080, 8096, 11434],
    online: true,
    exit: false,
    policy:
      '{\n  // Who can use what.\n  "allow_private_access": true,\n  "rules": [\n    {"src": ["role:member"], "dst": ["machine:*"], "allow": ["terminal"]},\n  ],\n}\n',
    // What the browser asked for, to count requests per screen.
    requests: [],
    alias: "homelab",
    desk: { port: 8080, scheme: "http" },
    counter: 0,
    // For screenshots: the pair on your own regions, or no region at all.
    ownPair: false,
    noRegions: false,
    // The workspace's own domain for private access, once added (check-private-domain.mjs).
    own: null,
    // Seeded sessions for check-sessions.mjs (own-accounts via pb-stub-sessions=own, cloud otherwise).
    ownSessions: [
      {
        session_id: "s_cur",
        current: true,
        client: "Chrome on Linux",
        address: "203.0.113.1",
        created_at: iso(10 * 86_400_000),
        last_seen_at: iso(5 * 86_400_000),
        expires_at: iso(-20 * 86_400_000),
        count: 1,
      },
      {
        session_id: "s_chrome_9",
        current: false,
        client: "Chrome on Linux",
        address: "198.51.100.9",
        created_at: iso(3_600_000),
        last_seen_at: iso(1_800_000),
        expires_at: iso(-29 * 86_400_000),
        count: 9,
      },
      ...Array.from({ length: 10 }, (_, i) => ({
        session_id: `s_ff_${i + 1}`,
        current: false,
        client: `Firefox ${i + 1} on macOS`,
        address: `203.0.113.${10 + i}`,
        created_at: iso((i + 2) * 86_400_000),
        last_seen_at: iso((i + 2) * 3_600_000),
        expires_at: iso(-25 * 86_400_000),
        count: 1,
      })),
    ],
    cliSessions: [
      ...[1, 2, 3].map((n) => ({
        cli_client_session_id: `cli_px_${n}`,
        client_id: "paperboat",
        client_label: "Pixel 9",
        device_type: "app",
        os: "android",
        scopes: ["machines:connect"],
        state: "active",
        created_at: iso(n * 86_400_000),
        last_used_at: iso(n * 3_600_000),
        approved_at: iso(n * 86_400_000),
        revoked_at: null,
        revocation_reason: null,
        current: false,
        machine_id: null,
      })),
      {
        cli_client_session_id: "cli_m1",
        client_id: "paperboat",
        client_label: "homelab",
        device_type: "desktop",
        os: "linux",
        scopes: ["machines:connect"],
        state: "active",
        created_at: iso(4 * 86_400_000),
        last_used_at: iso(6 * 3_600_000),
        approved_at: iso(4 * 86_400_000),
        revoked_at: null,
        revocation_reason: null,
        current: false,
        machine_id: "m1",
      },
    ],
  }
  const machine = () =>
    filled("machines/x", {
      id: "m1",
      alias: state.alias,
      name: state.alias,
      state: "active",
      online: state.online,
      can_manage: true,
      can_maintain: true,
      assigned_ip: "127.100.1.9",
      exit_node_offered: state.exit,
      exit_workspaces: state.exit ? ["personal"] : [],
      last_seen_at: iso(5_000),
      runtime_versions: { paperboatd: "1.4.0" },
      platform: "linux",
      architecture: "arm64",
      capabilities: { ...answerFor("machines/x").capabilities, tunnel_host: { configured: true, observed: true } },
      // What every paired machine has: without them its page is shorter than the placeholders it is compared with.
      owner_account: ana.id,
      workspace_root: "/home/ana",
      enrolled_at: yesterday,
    })
  const aliasOf = (id) => (id === "m1" ? state.alias : id === "m2" ? "victus" : id === "m3" ? "old-laptop" : undefined)
  /** Every name a service works under, the one shown first (shared/machineservices ServiceNames). */
  const namesOf = (s) => {
    const device = s.on?.kind === "host" && state.services.find((n) => n.id === s.on.id)
    const parents = device ? namesOf(device) : [aliasOf(s.machine_id) ?? state.alias]
    return [...(s.scope === "top_level" ? [s.name] : []), ...parents.map((parent) => `${s.name}.${parent}`)]
  }
  /** A service as the API returns it: named by its machine now, without the workspace the stub files it under. */
  const listed = ({ checking, ...s }) => {
    const alias = s.machine_id && aliasOf(s.machine_id)
    delete s.workspace
    if (checking && checking < Date.now()) s.ports = [22, 80]
    return {
      ...s,
      ...(alias && { machine_alias: alias }),
      ports_checking: Boolean(checking && checking > Date.now()),
      ...(alias && { names: namesOf(s) }),
      fqdn: `${alias ? namesOf(s)[0] : `${s.name}.*`}.${domain}`,
      ...(state.services.some((n) => n.on?.id === s.id) && {
        app_count: state.services.filter((n) => n.on?.id === s.id).length,
      }),
      ...(s.kind === "subnet" && { host_count: state.hosts.length }),
    }
  }
  const sharedDevice = () => ({
    ...answerFor("tunnels/tun1"),
    id: "tun1",
    created_by_host_id: "m1",
    name: state.tunnel.sent.name,
    access_mode: "private",
    desired_state: "active",
    paused_by_plan: false,
    stable_endpoint: "https://nas-443.tunnel.example.test",
    summary_code: state.tunnel.pin ? "ready" : "origin_unreachable",
  })
  const deviceRoute = () => ({
    ...sample(spec.components.schemas.TunnelRoute),
    id: "rte1",
    tunnel_id: "tun1",
    protocol: "http",
    desired_state: "active",
    host_match: { type: "managed_exact", hostname: "nas-443.tunnel.example.test" },
    path_prefix: null,
    origin: {
      scheme: "https",
      address: "nas:443",
      service: { id: "svc2", name: "nas", port: 443 },
      preserve_host: true,
      tls: { verification: state.tunnel.pin ? "pinned" : "system", pin: state.tunnel.pin || undefined },
    },
  })
  const ownDomain = () => {
    const record = (name, type, value, purpose, ready) => ({
      name,
      type,
      value,
      purpose,
      required: true,
      observed_values: ready ? [value] : [],
      record_status: ready ? "verified" : "missing",
    })
    const { hostname, ready } = state.own
    return filled("domains/x", {
      id: "d2",
      hostname,
      purpose: "private",
      state: ready ? "verified" : "pending_dns",
      dns_health: ready ? "healthy" : "missing",
      records: [
        record(`_paperboat.${hostname}`, "CNAME", "token.challenge.example.test", "verification", ready),
        record(`*.${hostname}`, "A", "127.100.0.1", "private_access", ready),
      ],
      certificate: { state: "not_applicable" },
      last_checked_at: iso(),
      used_by: [],
      used_by_others: 0,
    })
  }
  const refuse = (response, status, code, message) => json(response, status, { error: { code, message } })
  const discovery = (workspace) => {
    if (state.scan.state === "pending" && Date.now() > state.scan.until)
      state.scan = { state: "done", finished_at: iso() }
    const found = state.scan.finished_at ? state.neighbors : []
    return {
      state: state.scan.state,
      warm: true,
      ...(state.scan.finished_at && { finished_at: state.scan.finished_at }),
      items: found.map((n) => {
        const published = state.services.find(
          (s) => s.workspace === workspace && s.kind === "host" && s.target === n.ip,
        )
        return { ...n, ...(published && { published_service_id: published.id }) }
      }),
    }
  }
  const others = () =>
    [
      ["m2", "victus", true],
      ["m3", "old-laptop", false],
    ].map(([id, alias, online]) => ({ ...machine(), id, alias, name: alias, online, exit_node_offered: false }))
  const regions = () =>
    state.noRegions
      ? []
      : [
          {
            id: "home-lab",
            name: "Home lab",
            node_prefix: "home-lab",
            machines: state.servers.length,
            ready: state.servers.length,
          },
          { id: "office", name: "Office", node_prefix: "office", machines: 0, ready: 0 },
        ]
  const json = (response, status, body) => {
    response.writeHead(status, { "content-type": "application/json", "cache-control": "no-store" })
    response.end(JSON.stringify(body))
  }
  const ok = (response, data, status = 200) => json(response, status, { data })
  const read = (request) =>
    new Promise((resolve) => {
      let b = ""
      request.on("data", (c) => (b += c))
      request.on("end", () => resolve(b ? JSON.parse(b) : {}))
    })
  const api = createServer(async (request, response) => {
    const url = new URL(request.url, "http://x")
    const path = url.pathname.replace(/^\/v1\//, "")
    const method = request.method
    const workspace = url.searchParams.get("workspace") ?? "personal"
    const ownSessions = request.headers.cookie?.includes("pb-stub-sessions=own") ?? false
    state.requests.push(`${method} ${path}${url.search}`)
    if (path === "auth/csrf") return ok(response, { csrf_token: "stub" })
    if (method === "GET") {
      if (path === "me")
        return ok(response, {
          id: "usr_1",
          email: "ana@example.test",
          display_name: "Ana",
          status: "active",
          role: "user",
          workos_subject: "sub_1",
        })
      if (path === "workspaces")
        return ok(response, {
          items: [
            {
              id: "personal",
              name: "Personal",
              kind: "personal",
              role: "owner",
              default_access: { tunnels: "public" },
              machine_domains: [...(state.own?.ready ? [state.own.hostname] : []), "boats.example.test"],
            },
            { id: "acme", name: "Acme", kind: "team", role: "owner", default_access: { tunnels: "public" } },
          ],
        })
      if (path === "announcements") return ok(response, { banner: null, notices: [], unread: 0 })
      if (path === "client-configuration")
        return ok(response, {
          ...answerFor(path),
          features: ownSessions ? ["own_accounts"] : [],
          installer_base_url: "https://get.example.test",
          local_access_base_domain: domain,
          ssh_endings: ["ssh.example.test", domain],
          tunnel_base_domain: "tunnel.example.test",
          runtime_base_domain: "run.example.test",
        })
      if (path === "auth/sessions" || path === "auth/cli-client-sessions") {
        const all = path === "auth/sessions" ? state.ownSessions : state.cliSessions
        const limit = Math.max(1, Number(url.searchParams.get("limit") ?? 50))
        const offset = Math.max(0, Number(url.searchParams.get("offset") ?? 0))
        const items = all.slice(offset, offset + limit)
        const next_offset = offset + limit < all.length ? offset + limit : null
        return ok(response, { items, total: all.length, pagination: { limit, offset, total: all.length, next_offset } })
      }
      if (path === "tunnels/subdomain-availability")
        return ok(response, { ...answerFor(path), available: true, domain: "tunnel.example.test" })
      if (path.startsWith("billing/workspaces/")) {
        const billing = answerFor(path)
        return ok(response, { ...billing, limits: { ...billing.limits, raw_tunnels: { used: 0, limit: 5 } } })
      }
      if (path === "relays" || path === "edges") return ok(response, { items: managed, observed_at: iso() })
      if (path === "edges/pair" && state.ownPair)
        return ok(response, {
          kind: "self_hosted",
          automatic: false,
          primary: { id: "home-lab", name: "home-lab", status: "ready" },
          fallback: { id: "office", name: "office", status: "ready" },
        })
      if (path === "edges/pair")
        return ok(response, {
          kind: "managed",
          automatic: true,
          primary: { ...managed[0], best_rtt_ms: 21 },
          fallback: { ...managed[1], best_rtt_ms: 34 },
        })
      if (path.startsWith("selfhost/pools/"))
        return ok(response, { mode: path.endsWith("tunnel") ? "managed-only" : "mixed", installation_ids: [] })
      if (path === "selfhost/regions") return ok(response, regions())
      if (path === "selfhost/servers") {
        const servers = state.noRegions ? [] : state.servers
        return ok(response, {
          items: servers,
          total: servers.length,
          pagination: { limit: 50, offset: 0, total: servers.length, next_offset: null },
        })
      }
      if (path === "selfhost/installations")
        return ok(response, { items: [], total: 0, pagination: page(), counts: { ready: 0, enrolled: 0, pending: 0 } }) // no pool of your own
      if (path === "domains")
        return ok(response, {
          items: [
            filled("domains/x", {
              id: "d1",
              hostname: "dev.example.test",
              purpose: "tunnels",
              state: "verified",
              used_by: [],
              used_by_others: 0,
            }),
            ...(state.own ? [ownDomain()] : []),
          ],
          total: state.own ? 2 : 1,
          pagination: page(state.own ? 2 : 1),
        })
      // victus stands for a name with a DNS record of its own, which leads elsewhere.
      if (path.startsWith("private-names/"))
        return ok(response, { points_to_computer: !path.startsWith("private-names/victus.") })
      if (path === "services") {
        const [q, only, kind] = [
          url.searchParams.get("q")?.toLowerCase() ?? "",
          url.searchParams.get("machine_id"),
          url.searchParams.get("kind"),
        ]
        const items = state.services
          .filter((n) => n.workspace === workspace && (!only || n.machine_id === only) && (!kind || n.kind === kind))
          .map(listed)
          .filter((n) => `${n.fqdn} ${n.target ?? ""}`.toLowerCase().includes(q))
        return ok(response, { items, total: items.length, pagination: page(items.length) })
      }
      const hostsMatch = path.match(/^services\/([^/]+)\/hosts$/)
      if (hostsMatch) {
        const subnet = state.services.find((n) => n.workspace === workspace && n.id === hostsMatch[1])
        const q = url.searchParams.get("q")?.toLowerCase() ?? ""
        const items = state.hosts
          .filter((h) => `${h.ip} ${h.address} ${h.name ?? ""}`.toLowerCase().includes(q))
          .map((h) => {
            const published =
              subnet &&
              state.services.find(
                (n) =>
                  n.workspace === workspace &&
                  n.kind === "host" &&
                  n.machine_id === subnet.machine_id &&
                  n.target === h.ip,
              )
            return published ? { ...h, service_id: published.id } : h
          })
        return ok(response, { items, total: items.length, pagination: page(items.length) })
      }
      if (path === "machine-services") {
        const own = state.services.filter(
          (s) => s.workspace === "personal" && s.kind === "port" && s.machine_id === "m1",
        )
        const names = (scope) =>
          own.filter((s) => s.scope === scope).map(({ name, port }) => ({ name, port, workspace: "personal" }))
        const item = {
          machine_id: "m1",
          alias: state.alias,
          installation_generation: 1,
          boot_id: "boot-1",
          policy_generation: 1,
          announcement_generation: 1,
          expires_at: iso(-60_000),
          services: state.listening.flatMap((port) =>
            ["ipv4", "ipv6"].map((address_family) => ({ port, address_family })),
          ),
          udp_services: [],
          port_names: names("machine"),
          top_level_names: names("top_level"),
          front_desks: [{ workspace: "personal", ...state.desk }],
          lan_services: [],
          exit_node: state.exit,
        }
        return ok(response, { items: state.online ? [item] : [] })
      }
      if (path === "machines/m1/discovered") return ok(response, discovery(workspace))
      if (/^workspaces\/[^/]+\/policy$/.test(path))
        return ok(response, {
          ...answerFor(path),
          policy: state.policy,
          version: 3,
          can_edit: "all",
          updated_at: iso(60_000),
        })
      if (path === "machines") {
        // No recipe machines, so that tab is not there.
        const items = url.searchParams.get("source") === "recipe" ? [] : [machine(), ...others()]
        return ok(response, { items, pagination: page(items.length), total: items.length, next_cursor: "" })
      }
      if (path === "machines/summary")
        return ok(response, {
          total: 3,
          by_state: { online: 2, offline: 1, pending: 0 },
          by_platform: { linux: 3, macos: 0, windows: 0, android: 0, app: 0 },
        })
      if (path === "usage") {
        const by_path = [
          { mode: "relay", hosting: "managed", upload_bytes: 40e6, download_bytes: 60e6 },
          { mode: "direct", hosting: "peer", upload_bytes: 5e6, download_bytes: 9e6 },
        ]
        return ok(response, { ...answerFor(path), totals: { upload_bytes: 45e6, download_bytes: 69e6, by_path } })
      }
      if (path === "machines/m1") return ok(response, machine())
      if (path === "tunnels" && url.searchParams.has("service_id")) {
        const items = state.tunnel?.sent.service?.id === url.searchParams.get("service_id") ? [sharedDevice()] : []
        return ok(response, { items, total: items.length, pagination: page(items.length) })
      }
      if (path === "tunnels/tun1/subdomain-availability") {
        const subdomain = url.searchParams.get("subdomain")
        const available = subdomain !== "taken"
        return ok(response, { subdomain, available, ...(!available && { message: "This name is already taken." }) })
      }
      if (state.tunnel && path === "tunnels/tun1/domains") return ok(response, { items: [] })
      if (state.tunnel && path === "tunnels/tun1") return ok(response, sharedDevice())
      if (state.tunnel && path === "tunnels/tun1/routes")
        return ok(response, { ...answerFor(path), items: [deviceRoute(), ...(state.tunnel.routes ?? [])] })
      if (state.tunnel && path === "tunnels/tun1/status")
        return ok(response, {
          ...answerFor(path),
          untrusted_certificate: state.tunnel.pin ? undefined : { route_id: "rte1", pin: `sha256:${"ab".repeat(32)}` },
        })
      const other = others().find((each) => path === `machines/${each.id}`)
      if (other) return ok(response, other)
      if (path === "machines/m1/front-desk") return ok(response, state.desk)
      if (path === "machines/m1/network-latency")
        return ok(response, {
          items: [
            { region: "fsn1", role: "edge", name: "Falkenstein", rtt_ms: 21, self_hosted: false, placement: "primary" },
            { region: "hel1", role: "edge", name: "Helsinki", rtt_ms: 34, self_hosted: false, placement: "backup" },
            { region: "fsn1", role: "relay", name: "Falkenstein", rtt_ms: 25, self_hosted: false },
          ],
        })
    }
    // A device shared over HTTPS: its own certificate keeps the tunnel closed until exactly that one is pinned.
    if (method === "POST" && path === "machines/m1/tunnels") {
      state.tunnel = { sent: await read(request), pin: "" }
      return ok(response, sharedDevice(), 201)
    }
    if (method === "POST" && path === "tunnels/tun1/routes") {
      const sent = await read(request)
      const { service } = sent.origin
      const origin = {
        preserve_host: false,
        ...sent.origin,
        address: `nas:${service.port}`,
        service: { ...service, name: "nas" },
      }
      const made = { ...deviceRoute(), ...sent, origin, id: `rte${++state.counter}` }
      state.tunnel.routes = [...(state.tunnel.routes ?? []), made]
      return ok(response, state.tunnel.routes.at(-1), 201)
    }
    if (method === "POST" && path === "tunnels/tun1/domains")
      return ok(response, { ...sample(spec.components.schemas.TunnelDomain), ...(await read(request)) }, 201)
    if (method === "PATCH" && path === "tunnels/tun1/routes/rte1") {
      const { origin } = await read(request)
      if (origin?.tls?.verification !== "pinned") return refuse(response, 400, "invalid_request", "Pins only.")
      state.tunnel.pin = origin.tls.pin
      return ok(response, deviceRoute())
    }
    if (method === "POST" && path === "domains") {
      const { hostname, purpose } = await read(request)
      if (purpose !== "private") return refuse(response, 400, "invalid_domain", "The stub adds private domains only.")
      state.own = { hostname, ready: false }
      return ok(response, ownDomain(), 201)
    }
    if (method === "DELETE" && path === "domains/d2") {
      state.own = null
      return ok(response, {})
    }
    if (method === "DELETE" && path.startsWith("auth/sessions/")) {
      const id = decodeURIComponent(path.slice("auth/sessions/".length))
      const target = state.ownSessions.find((s) => s.session_id === id && !s.current)
      if (!target) return refuse(response, 404, "not_found", "Not found.")
      state.ownSessions =
        url.searchParams.get("group") === "1"
          ? state.ownSessions.filter((s) => s.current || s.client !== target.client)
          : state.ownSessions.filter((s) => s.session_id !== id)
      response.writeHead(204)
      return response.end()
    }
    if (method === "DELETE" && path.startsWith("auth/cli-client-sessions/")) {
      const id = decodeURIComponent(path.slice("auth/cli-client-sessions/".length))
      state.cliSessions = state.cliSessions.filter((s) => s.cli_client_session_id !== id)
      response.writeHead(204)
      return response.end()
    }
    if (method === "POST" && path === "services") {
      const body = await read(request)
      const same = (n) =>
        n.workspace === workspace &&
        n.scope === (body.scope ?? "machine") &&
        n.name === body.name &&
        n.on?.id === body.on &&
        n.machine_id === body.machine_id
      const found = state.services.find(same)
      if (found && (found.kind !== body.kind || (!body.on && found.target !== body.target)))
        return refuse(response, 409, "name_taken", `A service named ${body.name} already exists. Choose another name.`)
      const made =
        found ??
        service(`new${++state.counter}`, body.name, body.kind, {
          workspace,
          scope: body.scope ?? "machine",
          created_at: iso(),
        })
      const on = state.services.find((n) => n.id === body.on)
      Object.assign(made, {
        machine_id: body.machine_id,
        port: body.port,
        target: body.target ?? on?.target,
        ...(on && { on: { id: on.id, name: on.name, kind: on.kind } }),
      })
      if (body.kind === "host")
        Object.assign(made, {
          ports: body.ports ?? [],
          address: `127.100.128.${200 + state.counter}`,
          checking: Date.now() + 3_000,
        })
      if (!found) state.services.push(made)
      return ok(response, listed(made))
    }
    const hosts = path.match(/^services\/([^/]+)\/hosts$/)
    if (method === "POST" && hosts) {
      const { ip } = await read(request)
      if (!ip.startsWith("192.168.1."))
        return refuse(
          response,
          422,
          "not_in_subnet",
          "That address is not in this published subnet. Use an address inside its range, or publish the host as its own service.",
        )
      const made = subnetHost(Number(ip.split(".")[3]), "", [])
      state.hosts.push(made)
      return ok(response, made)
    }
    if (method === "POST" && /^workspaces\/[^/]+\/policy\/validate$/.test(path))
      return ok(response, { valid: true, errors: [], tests: { passed: 0, failed: 0 }, access_changes: [] })
    const woken = path.match(/^services\/([^/]+)\/wake$/)
    if (method === "POST" && woken) {
      // The machine sends the packet, then finds the device on a few seconds later.
      const wake = { requested_at: iso(), state: "waiting" }
      state.services.find((n) => n.id === woken[1]).wake = wake
      setTimeout(() => (wake.state = "on"), 3_000)
      return ok(response, { state: "pending" }, 202)
    }
    const one = state.services.find((n) => path === `services/${n.id}`)
    if (method === "PATCH" && one) {
      const { name, same_network, elsewhere, add_ports = [], remove_ports = [] } = await read(request)
      if (elsewhere) one.elsewhere = true // the check's own: the machine went to another network
      if (same_network) one.elsewhere = false
      if (name) one.name = name
      const kept = (one.ports ?? []).map(String).filter((port) => !remove_ports.includes(port))
      if (one.kind !== "port")
        one.ports = [...new Set([...kept, ...add_ports])]
          .sort((a, b) => parseInt(a) - parseInt(b))
          .map((port) => (/^\d+$/.test(port) ? Number(port) : port))
      return ok(response, listed(one))
    }
    if (method === "DELETE" && one) {
      state.services = state.services.filter((n) => n !== one && n.on?.id !== one.id)
      response.writeHead(204)
      return response.end()
    }
    if (method === "POST" && path === "machines/m1/discover") {
      state.scan = { ...state.scan, state: "pending", until: Date.now() + 2_500 }
      return ok(response, { state: "pending" }, 202)
    }
    if (method === "PUT" && path === "machines/m1/exit-node") {
      state.exit = (await read(request)).offered
      return ok(response, { offered: state.exit })
    }
    if (method === "PATCH" && path === "machines/m1") {
      Object.assign(state, { alias: (await read(request)).alias ?? state.alias })
      return ok(response, machine())
    }
    if (method === "PUT" && path === "machines/m1/front-desk") return ok(response, (state.desk = await read(request)))
    if (method !== "GET") return ok(response, {})
    const data = answerFor(path)
    if (data && Array.isArray(data.items) && !data.items.length) return ok(response, { ...data, pagination: page() })
    return data ? ok(response, data) : json(response, 404, { error: { code: "not_found", message: "stub" } })
  })
  await new Promise((resolve) => api.listen(0, "127.0.0.1", resolve))
  const freePort = () =>
    new Promise((resolve) => {
      const s = net().listen(0, "127.0.0.1", () => {
        const { port } = s.address()
        s.close(() => resolve(port))
      })
    })
  const port = await freePort()
  const next = spawn("bunx", ["next", "dev", "-p", String(port)], {
    cwd: consoleDir,
    stdio: process.env.DEBUG ? "inherit" : "ignore",
    env: {
      ...process.env,
      PAPERBOAT_SERVER_URL: `http://127.0.0.1:${api.address().port}`,
      WORKOS_REDIRECT_URI: `http://127.0.0.1:${port}/auth/callback`,
      NEXT_TELEMETRY_DISABLED: "1",
    },
  })
  const origin = `http://127.0.0.1:${port}`
  for (let i = 0; i < 240; i++) {
    if (
      await fetch(origin + "/auth/sign-in").then(
        () => true,
        () => false,
      )
    )
      break
    await new Promise((r) => setTimeout(r, 1000))
  }
  return {
    origin,
    state,
    stop: () => {
      next.kill("SIGTERM")
      api.close()
    },
  }
}
