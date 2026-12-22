// A stateful stub control plane for the Network browser checks, and the console started against it.
// Exports startNetworkStub(): { origin, apiOrigin, state, stop }. Nothing real is read or sent.
//   - Network: your regions (home-lab with 2 edges and 2 relays, office empty), Paperboat's regions (so a check can
//     see they are not shown), the workspace's pair, pools, domains, port names, one managed machine with its front desk.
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

const deref = (schema) => (schema?.$ref ? deref(spec.components.schemas[schema.$ref.split("/").pop()]) : schema)
function sample(schema, depth = 0) {
  schema = deref(schema)
  if (!schema || depth > 6) return null
  if (schema.allOf) return Object.assign({}, ...schema.allOf.map((part) => sample(part, depth + 1)))
  if (schema.oneOf || schema.anyOf) return sample((schema.oneOf ?? schema.anyOf)[0], depth + 1)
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

/** A port name as the API returns it: without the workspace the stub files it under. */
const inWorkspace = (name) => Object.fromEntries(Object.entries(name).filter(([key]) => key !== "workspace"))

const page = (total = 0) => ({ limit: 50, offset: 0, total, next_offset: null })
const managed = [
  { id: "fsn1", name: "Falkenstein", status: "ready" },
  { id: "hel1", name: "Helsinki", status: "ready" },
]
const installation = (id, node, name, capability, region, over = {}) => ({
  installation_id: id,
  node_id: node,
  endpoint_host: `${name}.example.test`,
  name,
  capability,
  ready: true,
  draining: false,
  trust_notice: "",
  scope_kind: "account",
  scope_id: "usr_1",
  enrollment_state: "enrolled",
  region,
  version: "1.4.2",
  last_heartbeat_at: iso(20_000),
  ...over,
})

export async function startNetworkStub() {
  const state = {
    installs: [
      installation("i1", "n1", "edge-fra", "tunnel", "home-lab"),
      installation("i2", "n2", "edge-ams", "tunnel", "home-lab", { version: "1.4.1", update_available: "1.4.2" }),
      installation("i3", "n3", "relay-fra", "relay", "home-lab"),
      installation("i4", "n4", "relay-ams", "relay", "home-lab"),
    ],
    // Seeded names (the port-names check only touches its own c8pn* names); each carries its workspace.
    portNames: [
      {
        workspace: "personal",
        id: "seed1",
        scope: "machine",
        name: "jellyfin",
        port: 8096,
        machine_id: "m1",
        machine_alias: "homelab",
      },
      { workspace: "personal", id: "seed2", scope: "all_machines", name: "grafana", port: 3000 },
      {
        workspace: "personal",
        id: "seed3",
        scope: "top_level",
        name: "notes",
        port: 8080,
        machine_id: "m1",
        machine_alias: "homelab",
      },
    ],
    alias: "homelab",
    desk: { port: 8080, scheme: "http" },
    counter: 0,
    // For screenshots: the pair on your own regions, or no region at all.
    ownPair: false,
    noRegions: false,
  }
  const machine = () =>
    filled("machines/x", {
      id: "m1",
      alias: state.alias,
      name: state.alias,
      state: "active",
      online: true,
      can_manage: true,
      assigned_ip: "100.64.0.9",
      last_seen_at: iso(5_000),
      runtime_versions: { paperboatd: "1.4.0" },
      platform: "linux",
      architecture: "arm64",
    })
  const others = () => [["m2", "victus", true], ["m3", "old-laptop", false]].map(([id, alias, online]) => ({ ...machine(), id, alias, name: alias, online }))
  const regions = () =>
    state.noRegions
      ? []
      : [
          {
            id: "home-lab",
            name: "Home lab",
            machines: 4,
            ready: state.installs.filter((i) => i.ready).length,
          },
          { id: "office", name: "Office", machines: 0, ready: 0 },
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
            { id: "personal", name: "Personal", kind: "personal", role: "owner" },
            { id: "acme", name: "Acme", kind: "team", role: "owner" },
          ],
        })
      if (path === "announcements") return ok(response, { banner: null, notices: [], unread: 0 })
      if (path === "client-configuration")
        return ok(response, {
          ...answerFor(path),
          installer_base_url: "https://get.example.test",
          local_access_base_domain: "boats.example.test",
          preview_base_domain: "preview.example.test",
          tunnel_base_domain: "tunnel.example.test",
          runtime_base_domain: "run.example.test",
        })
      if (path === "relays" || path === "edges") return ok(response, { items: managed, observed_at: iso() })
      if (path === "edges/pair" && state.ownPair)
        return ok(response, {
          kind: "self_hosted",
          primary: { id: "home-lab", name: "home-lab", status: "ready" },
          fallback: { id: "office", name: "office", status: "ready" },
        })
      if (path === "edges/pair")
        return ok(response, {
          kind: "managed",
          primary: { ...managed[0], best_rtt_ms: 21 },
          fallback: { ...managed[1], best_rtt_ms: 34 },
        })
      if (path.startsWith("selfhost/pools/"))
        return ok(response, { mode: path.endsWith("tunnel") ? "managed-only" : "mixed", installation_ids: [] })
      if (path === "selfhost/regions") return ok(response, regions())
      if (path === "selfhost/installations") {
        const capability = url.searchParams.get("capability")
        const items = state.noRegions ? [] : state.installs.filter((i) => (!capability || i.capability === capability) && (!url.searchParams.get("region") || i.region === url.searchParams.get("region")))
        return ok(response, {
          installations: items,
          pagination: page(items.length),
          counts: { ready: items.length, enrolled: items.length, pending: 0 },
        })
      }
      if (path === "domains")
        return ok(response, {
          items: [filled("domains/x", { id: "d1", hostname: "dev.example.test", state: "verified", used_by: [] })].map(
            (d) => d,
          ),
          pagination: page(1),
        })
      // A top-level name equal to the machine's alias is used by the machine: the name is shadowed.
      if (path === "port-names")
        return ok(response, {
          items: state.portNames
            .filter((n) => n.workspace === workspace)
            .map((n) => ({
              ...inWorkspace(n),
              shadowed: n.scope === "top_level" && n.name === state.alias,
            })),
        })
      if (path === "machines") {
        // No recipe machines, so that tab is not there.
        const items = url.searchParams.get("source") === "recipe" ? [] : [machine(), ...others()]
        return ok(response, { items, pagination: page(items.length), total: items.length, next_cursor: "" })
      }
      if (path === "machines/summary")
        return ok(response, { total: 3, by_state: { online: 2, offline: 1, pending: 0 }, by_platform: { linux: 3, macos: 0, windows: 0 } })
      if (path === "usage") {
        const by_path = [{ mode: "relay", hosting: "managed", upload_bytes: 40e6, download_bytes: 60e6 }, { mode: "direct", hosting: "peer", upload_bytes: 5e6, download_bytes: 9e6 }]
        return ok(response, { ...answerFor(path), totals: { upload_bytes: 45e6, download_bytes: 69e6, by_path } })
      }
      if (path === "machines/m1") return ok(response, machine())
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
    if (method === "POST" && path === "port-names") {
      const body = await read(request)
      const same = (n) =>
        n.workspace === workspace &&
        n.scope === body.scope &&
        n.name === body.name &&
        (body.scope !== "machine" || n.machine_id === body.machine_id)
      const found = state.portNames.find(same)
      const record = found ?? {
        workspace,
        id: `pn${++state.counter}`,
        scope: body.scope,
        name: body.name,
        machine_id: body.machine_id,
        machine_alias: body.machine_id ? state.alias : undefined,
      }
      record.port = body.port
      if (!found) state.portNames.push(record)
      return ok(response, { ...inWorkspace(record), shadowed: false }, 201)
    }
    const removal = path.match(/^port-names\/([^/]+)$/)
    if (method === "DELETE" && removal) {
      state.portNames = state.portNames.filter((n) => n.id !== removal[1])
      return ok(response, null)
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
