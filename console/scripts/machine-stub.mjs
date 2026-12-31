// The machine's side of the encrypted channel (lib/terminal/machine-channel.ts) for browser checks on a stub control plane, which
// never sees these answers in production either: the stub's API issues `machineTicket`, and `stubMachines` puts a stand-in for the
// browser's encryption worker into the page that answers in the machine's place.
import { createHmac } from "node:crypto"

const root = { root_key_id: "key_stub", fingerprint: "0".repeat(64) }

/** The API's answer to POST machines/{id}/browser-ticket. */
export const machineTicket = (machine_id) => ({
  stream_url: "wss://edge.example.test/v1/browser-terminal",
  edge_node_id: "edge_stub",
  subprotocols: ["paperboat.browser-terminal.e2ee.v1", "pb-ticket.stub"],
  expires_at: new Date(Date.now() + 30_000).toISOString(),
  role: "machine",
  machine_id,
  owner_account_id: "usr_1",
  root_public_key: "stub",
  root_key_id: root.root_key_id,
  root_fingerprint: root.fingerprint,
})

/** `inbox`: the files each machine lists (`{ id, name, size, received_at }`), by machine id. A file reads as `content[id]`, else as zeros.
 *  A folder has `folder: true` and `children`, its own entries in the order listed, and `left_out: true` when it holds links. Every
 *  entry at any depth has its own id, which every call takes. A folder reads as `<name>.zip`. A send to another machine arrives at once.
 *  `terminals`: what each machine says about its terminals, by machine id and terminal id, after `delay` ms; the page of
 *  one of them connects to an empty screen;
 *  `sends`: the files (`{ basename, size, sha256 }`) of sends to the account's machines, by request id. */
export async function stubMachines(context, answers) {
  await context.route("**/terminal/browser-terminal-worker.js*", (route) =>
    route.fulfill({
      contentType: "text/javascript",
      body: `(${worker})(${JSON.stringify(answers)}, ${JSON.stringify(root)})`,
    }),
  )
  await context.route("**/api/v1/terminal-sessions/*/browser-ticket", (route) => {
    const id = new URL(route.request().url()).pathname.split("/").at(-2)
    const machine = Object.keys(answers.terminals ?? {}).find((one) => answers.terminals[one][id])
    if (!machine) return route.fallback()
    return route.fulfill({ json: { data: { ...machineTicket(machine), role: "owner" } } })
  })
}

// Runs in the page's worker: only its arguments are in scope.
function worker({ inbox = {}, content = {}, terminals = {}, sends = {}, delay = 0 }, root) {
  const machines = new Map()
  let last = 0
  const missing = { error: "inbox_file_not_found", message: "This file is no longer in the Inbox." }
  const find = (files, id) => {
    for (const file of files) {
      const found = file.id === id ? file : file.children && find(file.children, id)
      if (found) return found
    }
  }
  const without = (files, id) =>
    files
      .filter((file) => file.id !== id)
      .map((file) => {
        if (!file.children) return file
        const children = without(file.children, id)
        return { ...file, children, items: file.items === undefined ? undefined : children.length }
      })
  const listed = (files) => files.map((file) => ({ ...file, children: undefined, left_out: undefined }))
  const methods = {
    ready: () => null,
    createIdentity: () => ({ id: `identity_${++last}`, public_key_sha256: "0".repeat(64) }),
    inspectRoot: () => root,
    connect: ([, config], callbackID) => {
      const connection_id = `connection_${++last}`
      machines.set(connection_id, config.machine_id)
      const session_id = config.terminal_session_id
      const shown = terminals[config.machine_id]?.[session_id]
      const opened = shown
        ? [
            {
              type: "attached",
              connection_id,
              role: "owner",
              columns: 80,
              rows: 24,
              screen: new Uint8Array(),
              screen_sequence: "1",
            },
            {
              type: "event",
              connection_id,
              capability: "terminal.v1",
              payload: { event: "participants", session_id, ...shown, program_status: shown.status },
            },
          ]
        : []
      setTimeout(
        () =>
          self.postMessage({
            type: "events",
            callbackID,
            batch: { id: 1, events: [{ type: "state", connection_id, state: "connected" }, ...opened] },
          }),
        5,
      )
      return { id: connection_id }
    },
    machineRequest: async ([connection, { action, file_id, session_ids = [], lists, grant }]) => {
      const machine = machines.get(connection)
      const files = inbox[machine] ?? []
      if (action === "inbox-list" && file_id) {
        const folder = find(files, file_id)
        const items = folder?.children
        return items ? { result: { items: listed(items), total: items.length, left_out: folder.left_out } } : missing
      }
      if (action === "inbox-list") return { result: { items: listed(files), total: files.length } }
      if (action === "inbox-send") {
        const size = find(files, file_id)?.size
        return size === undefined ? missing : { result: { state: "sent", sent: size, size } }
      }
      if (action === "terminal-details") {
        if (grant !== `grant ${machine}`)
          return { error: "not_found_or_forbidden", message: "This grant is not for this machine." }
        await new Promise((resolve) => setTimeout(resolve, delay))
        if (lists)
          return {
            result: {
              sessions: [],
              lists: lists
                .filter((one) => sends[one.request_id])
                .map(({ request_id }) => ({ request_id, files: sends[request_id] })),
            },
          }
        const shown = terminals[machine] ?? {}
        return {
          result: {
            sessions: session_ids
              .filter((id) => shown[id])
              .map((id) => ({ session_id: id, state: "running", ...shown[id] })),
          },
        }
      }
      if (action !== "inbox-delete") return { error: "invalid_request", message: "The stub does not answer this." }
      if (!find(files, file_id)) return missing
      inbox[machine] = without(files, file_id)
      return { result: {} }
    },
    machineRead: ([connection, { file_id, offset = 0, length }]) => {
      const file = find(inbox[machines.get(connection)] ?? [], file_id)
      if (!file) return missing
      const stored = content[file_id]
      const text = stored && new TextEncoder().encode(stored)
      const size = text ? text.length : file.size
      const data = text ? text.slice(offset, offset + length) : new Uint8Array(Math.min(length, size - offset))
      const name = file.folder ? `${file.name}.zip` : file.name
      return { result: { name, size, etag: '"stub"', offset, length: data.length }, data }
    },
  }
  self.onmessage = ({ data }) => {
    if (data.type !== "call") return
    Promise.resolve(methods[data.method]?.(data.args, data.callbackID)).then((value) =>
      self.postMessage({ type: "result", id: data.id, value }),
    )
  }
}

/** What signed the stub's failed webhook, the way Stripe signs. */
export const stubWebhookSecret = "whsec_stub"

/** The inspector's captures of a machine, in the terminal worker's place; `asked` collects the credentials asked for. */
export async function stubInspector(context, { asked = [], owner = () => "m1", strange = false } = {}) {
  const now = Date.now()
  const event = JSON.stringify({
    id: "evt_1042",
    type: "invoice.paid",
    data: { customer: "cus_81", amount: 4200, lines: [{ sku: "team", seats: 6 }] },
  })
  const signedAt = Math.floor(now / 1000) - 30
  const signature = `t=${signedAt},v1=${createHmac("sha256", stubWebhookSecret).update(`${signedAt}.${event}`).digest("hex")}`
  const body = `(${inspectorWorker})(${now}, ${JSON.stringify(event)}, ${JSON.stringify(signature)}, ${strange})`
  await context.route("**/terminal/browser-terminal-worker.js*", (route) =>
    route.fulfill({ contentType: "text/javascript", body }),
  )
  const expires_at = new Date(Date.now() + 3_600_000).toISOString()
  await context.route("**/api/v1/inspector/**", (route) => {
    const path = new URL(route.request().url()).pathname
    const body = route.request().postDataJSON?.() ?? {}
    if (path.endsWith("/credentials")) asked.push(body)
    const data = path.endsWith("/browser-ticket")
      ? {
          role: "inspector",
          machine_id: owner(),
          stream_url: "wss://edge.example.test/inspector",
          subprotocols: ["paperboat.browser-terminal.e2ee.v1", "pb-ticket.check"],
          owner_account_id: "acct",
          root_public_key: "key",
          root_fingerprint: "0".repeat(64),
          root_key_id: "root",
          expires_at,
        }
      : { credential_id: `cred_${asked.length}`, token: "check", expires_at }
    return route.fulfill({ contentType: "application/json", body: JSON.stringify({ data }) })
  })
}

/** Runs in the worker: the daemon's inspector API over fixed captures (inspectorapi/service.go). */
function inspectorWorker(now, event, signature, strange) {
  let serial = 0
  const b64 = (text) => btoa(text)
  const record = (ago, ms, method, path, status, over = {}) => {
    const { type = "application/json", request = "", response = "", requestType = "application/json", ...rest } = over
    const at = now - ago * 1000
    return {
      id: `cap_${String(++serial).padStart(3, "0")}`,
      method,
      url: `http://localhost:3000${path}`,
      url_truncated: false,
      request_headers: {
        Accept: ["*/*"],
        "Accept-Encoding": ["gzip, br"],
        "User-Agent": ["Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/143.0 Safari/537.36"],
        "X-Forwarded-For": ["203.0.113.24"],
        "X-Forwarded-Host": ["grafana.tunnel.example.test"],
        "X-Forwarded-Proto": ["https"],
        ...(request && { "Content-Type": [requestType], "Content-Length": [String(request.length)] }),
        ...rest.headers,
      },
      response_headers: status ? { "Content-Type": [type], "Cache-Control": ["no-store"], Server: ["app"] } : null,
      headers_truncated: false,
      request_body: request,
      request_body_state: "complete",
      response_body: response,
      response_body_state: status ? "complete" : "dropped",
      response_status: status,
      error_code: "",
      state: "complete",
      request_bytes: request.length,
      response_bytes: response.length,
      started_at: new Date(at).toISOString(),
      ...(status && { responded_at: new Date(at + ms * 0.8).toISOString() }),
      finished_at: new Date(at + ms).toISOString(),
      ...rest,
      headers: undefined,
    }
  }
  const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
  const sets = {}
  const make = () => [
    ...Array.from({ length: 18 }, (_, i) =>
      record(900 - i * 30, 12 + ((i * 37) % 90), "GET", `/api/dashboards/${100 + i}`, 200, {
        response: JSON.stringify({ id: 100 + i, title: `Dashboard ${i}` }),
      }),
    ),
    record(240, 31, "GET", "/assets/app-4f1c9a.js", 200, {
      type: "text/javascript",
      response: "export const start = () => {}",
      response_body_state: "truncated",
      response_bytes: 482_113,
    }),
    record(200, 8, "GET", "/logo.png", 200, {
      type: "image/png",
      response: png,
      response_body_encoding: "base64",
      response_bytes: 70,
    }),
    record(170, 44, "POST", "/login", 302, {
      request: "user=ada&next=%2Fhome",
      requestType: "application/x-www-form-urlencoded",
    }),
    record(130, 6, "GET", "/favicon.ico", 404, { type: "text/plain", response: "not found" }),
    record(110, 900_000, "GET", "/events", 200, {
      type: "text/event-stream",
      response: "data: one\n\n",
      response_body_state: "truncated",
      cut: true,
    }),
    record(100, 2140, "GET", "/api/reports?range=30d&format=csv", 200, {
      type: "text/csv",
      response: "day,visits\n2026-12-01,412\n2026-12-02,398\n",
    }),
    record(80, 3, "GET", "/socket", 101, {
      type: "",
      response_body_state: "unsupported",
      replay_ineligible: "stream_unsupported",
    }),
    record(60, 4, "GET", "/api/health", 0, { error_code: "origin_refused" }),
    record(30, 512, "POST", "/hooks/billing", 500, {
      request: event,
      response: '{"error":"no such customer","trace":["billing.apply","store.find"]}',
      headers: { "Stripe-Signature": [signature] },
    }),
    record(5, 38, "POST", "/hooks/billing", 200, {
      request: event,
      response: '{"ok":true}',
      headers: { "X-Signature": ["t=1766400060,v1=91ac"], Authorization: ["Bearer stub-token"] },
    }),
  ]
  // Bodies that would hold a page up or run in it, on the temporary tunnel only.
  const oddities = () =>
    [
      ["long-line", "text/plain", "x".repeat(65_000)],
      ["deep", "application/json", "[".repeat(30_000) + "]".repeat(30_000)],
      ["wide", "application/json", `[${"1,".repeat(30_000)}1]`],
      [
        "html",
        "text/html",
        '<script>window.ran = 1</script><img src="https://example.test/x" onerror="window.ran = 1">',
      ],
    ].map(([name, type, response]) => record(2_000, 5, "GET", `/strange/${name}`, 200, { type, response }))
  const setOf = (route, resource) =>
    (sets[route] ??= {
      records: route === "r2" ? [] : [...(strange && resource === "tunnel_p1" ? oddities() : []), ...make()],
      enabled: route !== "r2",
      bodies: route !== "r2",
    })
  const reply = (status, body) => ({ result: { status, body } })
  const inspector = ({ method, path, query, body }) => {
    const set = setOf(query?.route ?? body?.route_id, query?.resource ?? body?.resource_id)
    if (path.endsWith("/policy")) {
      Object.assign(set, { enabled: body.enabled, bodies: body.capture_request_body })
      return reply(200, {})
    }
    if (path.endsWith("/replay")) {
      const from = set.records.find((each) => each.id === body.capture_id)
      if (body.edit?.path?.startsWith("/outside"))
        return reply(400, { code: "invalid_inspector_request", reason: "edit_path_outside" })
      const next = {
        ...record(0, 21, body.edit?.method ?? from.method, body.edit?.path ?? new URL(from.url).pathname, 200, {
          request: body.edit?.body ?? from.request_body,
          response: '{"ok":true}',
        }),
        replay_of: from.id,
      }
      Object.assign(next.request_headers, from.request_headers)
      for (const [name, values] of Object.entries(body.edit?.headers ?? {})) next.request_headers[name] = values
      next.started_at = new Date().toISOString()
      next.responded_at = new Date(Date.now() + 17).toISOString()
      next.finished_at = new Date(Date.now() + 21).toISOString()
      set.records.push(next)
      return reply(200, { replay_record_id: next.id, response_status: 200 })
    }
    if (method === "DELETE") {
      set.records = []
      return reply(200, {})
    }
    if (path.endsWith("/records")) {
      const from = query.cursor ? set.records.findIndex((each) => each.id === query.cursor) + 1 : 0
      const open =
        set.enabled && set.records.length
          ? [
              {
                id: "open_1",
                method: "GET",
                url: "http://localhost:3000/api/live",
                started_at: new Date(now - 12_000).toISOString(),
              },
            ]
          : []
      return reply(200, {
        records: set.records.slice(from),
        next_cursor: "",
        open,
        missed: 0,
        enabled: set.enabled,
        bodies: set.bodies,
        raw: set.bodies,
      })
    }
    return reply(
      200,
      set.records.find((each) => path.endsWith(each.id)),
    )
  }
  const methods = {
    ready: () => true,
    createIdentity: () => ({ id: "identity", public_key_sha256: b64("key") }),
    inspectRoot: () => ({ root_key_id: "root", fingerprint: "0".repeat(64) }),
    connect: () => ({ id: "connection" }),
    inspectorRequest: (_, payload) => inspector(payload),
  }
  self.onmessage = ({ data }) => {
    if (data.type !== "call") return
    self.postMessage({ type: "result", id: data.id, value: methods[data.method]?.(...data.args) })
    if (data.method === "connect")
      setTimeout(
        () =>
          self.postMessage({
            type: "events",
            callbackID: data.callbackID,
            batch: { id: 1, events: [{ type: "state", connection_id: "connection", state: "connected" }] },
          }),
        20,
      )
  }
}
