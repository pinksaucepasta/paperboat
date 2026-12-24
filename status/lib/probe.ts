import type { Catalog, Env, StatusNode } from "./types.ts"
import { refused } from "./hub.ts"
import { loadCatalog, unitIds, type Notice, type Reported } from "./store.ts"
import { nodeUnitId } from "./nodes.ts"

const SKEW_MS = 120_000
const hex = (s: string) => Uint8Array.from(s.match(/../g) ?? [], (b) => parseInt(b, 16))

export async function sign(key: string, message: string): Promise<string> {
  const k = await crypto.subtle.importKey(
    "raw",
    new TextEncoder().encode(key),
    { name: "HMAC", hash: "SHA-256" },
    false,
    ["sign"],
  )
  const mac = new Uint8Array(await crypto.subtle.sign("HMAC", k, new TextEncoder().encode(message)))
  return [...mac].map((b) => b.toString(16).padStart(2, "0")).join("")
}

/** `maintenance`, from the Worker's own "Public read" check only: the server's notice, null when the check passed, absent when it says neither. */
export interface Parsed {
  vantage: string
  probeTs: number
  netOk: boolean
  build: string
  results: Reported
  maintenance?: Notice | null
}

type Signed = { vantage: string; ts: number; data: Record<string, unknown>; cat: Catalog }

/** A signed write is `HMAC-SHA256(vantage key, "<vantage>\n<timestamp>\n<body>")` in x-status-signature, from a declared vantage with a key and a timestamp within SKEW_MS. */
export async function verifySigned(env: Env, request: Request, body: string, now: number): Promise<Signed | string> {
  let keys: Record<string, string>
  let data: Record<string, unknown>
  try {
    keys = JSON.parse(env.PROBE_KEYS)
    data = JSON.parse(body)
  } catch {
    return "bad request"
  }
  if (!data || typeof data !== "object" || Array.isArray(data)) return "bad request"
  const vantage = data.vantage
  const cat = await loadCatalog(env.DB),
    sig = request.headers.get("x-status-signature") ?? ""
  if (!/^[0-9a-f]{64}$/.test(sig)) return "bad signature" // not one of ours: not worth a write
  const known = typeof vantage === "string" && cat.vantages.includes(vantage) && Boolean(keys[vantage])
  const no = async (why: string) => {
    await refused(env, known ? (vantage as string) : null, why, now)
    return why
  }
  if (!known || typeof vantage !== "string") return no("unknown vantage")
  const key = await crypto.subtle.importKey(
    "raw",
    new TextEncoder().encode(keys[vantage]),
    { name: "HMAC", hash: "SHA-256" },
    false,
    ["verify"],
  )
  if (!(await crypto.subtle.verify("HMAC", key, hex(sig), new TextEncoder().encode(`${vantage}\n${data.ts}\n${body}`))))
    return no("bad signature")
  if (typeof data.ts !== "number" || Math.abs(now - data.ts) > SKEW_MS) return no("stale timestamp")
  return { vantage, ts: data.ts, data, cat }
}

/** A probe write: a signed body with the results of this minute. Returns the parsed body or an error. */
export async function verifyProbe(env: Env, request: Request, body: string, now: number): Promise<Parsed | string> {
  const signed = await verifySigned(env, request, body, now)
  if (typeof signed === "string") return signed
  const { vantage, ts, data, cat } = signed
  if (typeof data.net_ok !== "boolean") return "bad request" // a signed alert post replayed here carries no net_ok: it must not become a no-internet heartbeat
  const results: Reported = {}
  const known = new Set(
    cat.components
      .flatMap((c) => c.units)
      .filter((u) => u.vantage === vantage)
      .map((u) => u.feed ?? u.id),
  ) // this vantage's own checks, by the name it reports them
  if (data.net_ok === true && Array.isArray(data.results)) {
    for (const r of data.results.slice(0, 500)) {
      if (r && typeof r.unit === "string" && known.has(r.unit) && typeof r.ok === "boolean")
        results[r.unit] = [
          r.ok ? 1 : 0,
          Math.max(0, Math.round(Number(r.ms) || 0)),
          typeof r.error === "string" ? r.error.slice(0, 160) : undefined,
        ]
    }
  }
  return {
    vantage,
    probeTs: ts,
    netOk: data.net_ok === true,
    build: typeof data.build === "string" ? data.build : "",
    results,
  }
}

/** A probe host asks which managed nodes to check: the same signature as a report, over `<vantage>\n<timestamp>\nnodes`, in headers. Returns the vantage name or an error. */
export async function verifyNodesRequest(
  env: Env,
  request: Request,
  now: number,
): Promise<{ vantage: string } | string> {
  const vantage = request.headers.get("x-status-vantage") ?? "",
    ts = Number(request.headers.get("x-status-ts"))
  let keys: Record<string, string>
  try {
    keys = JSON.parse(env.PROBE_KEYS)
  } catch {
    return "bad request"
  }
  if (!(await loadCatalog(env.DB)).vantages.includes(vantage) || !keys[vantage]) return "unknown vantage"
  if (!Number.isFinite(ts) || Math.abs(now - ts) > SKEW_MS) return "stale timestamp"
  const key = await crypto.subtle.importKey(
    "raw",
    new TextEncoder().encode(keys[vantage]),
    { name: "HMAC", hash: "SHA-256" },
    false,
    ["verify"],
  )
  const sig = request.headers.get("x-status-signature") ?? ""
  if (
    !/^[0-9a-f]{64}$/.test(sig) ||
    !(await crypto.subtle.verify("HMAC", key, hex(sig), new TextEncoder().encode(`${vantage}\n${ts}\nnodes`)))
  )
    return "bad signature"
  return { vantage }
}

const MAX_BODY = 65_536

/** At most MAX_BODY bytes of the body, as text: a check URL that streams forever cannot exhaust the Worker. */
async function bodyHead(res: Response): Promise<string> {
  const reader = res.body?.getReader()
  if (!reader) return ""
  const chunks: Uint8Array[] = []
  let size = 0
  while (size < MAX_BODY) {
    const { done, value } = await reader.read()
    if (done) break
    chunks.push(value)
    size += value.length
  }
  await reader.cancel().catch(() => undefined)
  return new TextDecoder().decode(await new Blob(chunks as BlobPart[]).arrayBuffer()).slice(0, MAX_BODY)
}

/** The notice of a server in maintenance (503, code `maintenance`); undefined for any other answer. */
function notice(body: string): Notice | undefined {
  try {
    const { error } = JSON.parse(body) as {
      error?: { code?: unknown; details?: { text?: unknown; expected_end?: unknown } }
    }
    if (error?.code !== "maintenance") return undefined
    const end = Date.parse(String(error.details?.expected_end))
    return {
      text: typeof error.details?.text === "string" ? error.details.text.slice(0, 2000) : "",
      ...(Number.isFinite(end) && { end }),
    }
  } catch {
    return undefined
  }
}

/** Something accepts TCP connections at host:port, or this rejects. */
export type Tcp = (host: string, port: number) => Promise<void>
const TCP_TIMEOUT_MS = 5000
const TCP_PARALLEL = 4
const MAX_NODES_A_RUN = 15 // a free Worker run has 50 outside connections in all
const SECOND_LOOKS = 2 // more nodes of a region to ask before its first one counts for all of them
const workerTcp: Tcp = async (host, port) => {
  const { connect } = await import("cloudflare:sockets") // only the Workers runtime has it
  const socket = connect({ hostname: host, port })
  let timer: ReturnType<typeof setTimeout> | undefined
  try {
    await Promise.race([
      socket.opened,
      new Promise((_, reject) => {
        timer = setTimeout(() => reject(new Error("timeout")), TCP_TIMEOUT_MS)
      }),
    ])
  } finally {
    clearTimeout(timer)
    await socket.close().catch(() => undefined)
  }
}

/** An HTTPS answer from `address:port` for the name `host`: the certificate must be valid for `host` (the SNI and the check), whatever name the address has. */
export type Https = (
  address: string,
  port: number,
  host: string,
  path: string,
) => Promise<{ status: number; body: string }>
export const EDGE_HTTPS_PORT = 443
/** The status and body (cut at MAX_BODY) of one raw HTTP/1.0 answer; HTTP/1.0 so the body is never chunked. */
export function parseResponse(raw: string): { status: number; body: string } {
  const head = raw.indexOf("\r\n\r\n")
  const status = /^HTTP\/1\.[01] (\d{3})/.exec(raw)
  if (head < 0 || !status) throw new Error("not an HTTP answer")
  return { status: Number(status[1]), body: raw.slice(head + 4, head + 4 + MAX_BODY) }
}
const parseable = (raw: string) => {
  try {
    parseResponse(raw)
    return true
  } catch {
    return false
  }
}
/** The whole answer is in: its head is complete and as many body bytes as Content-Length says have arrived (an edge that keeps the connection open must not time out). */
function answered(raw: string): boolean {
  const head = raw.indexOf("\r\n\r\n")
  const length = /\r\ncontent-length: *(\d+)/i.exec(raw.slice(0, head < 0 ? 0 : head))
  return head >= 0 && length !== null && raw.length - head - 4 >= Number(length[1])
}
const workerHttps: Https = async (address, port, host, path) => {
  const { connect } = await import("cloudflare:sockets")
  // The connection goes to the node's own address; TLS (SNI and certificate) is for the served name, as `curl --resolve` does on the probe device.
  const socket = connect({ hostname: address, port }, { secureTransport: "starttls", allowHalfOpen: false }).startTls({
    expectedServerHostname: host,
  })
  let timer: ReturnType<typeof setTimeout> | undefined
  try {
    return await Promise.race([
      (async () => {
        const out = socket.writable.getWriter() // the first write waits for the connection and the handshake
        await out.write(
          new TextEncoder().encode(`GET ${path} HTTP/1.0\r\nHost: ${host}\r\nUser-Agent: paperboat-status\r\n\r\n`),
        )
        const reader = socket.readable.getReader()
        const chunks: Uint8Array[] = []
        let raw = ""
        for (let size = 0; size < MAX_BODY && !answered(raw);) {
          const { done, value } = await reader.read().catch((e) => {
            if (parseable(raw)) return { done: true, value: undefined }
            throw e
          }) // a close without close_notify after a whole answer is still an answer
          if (done) break
          chunks.push(value)
          size += value.length
          raw = new TextDecoder().decode(await new Blob(chunks as BlobPart[]).arrayBuffer())
        }
        return parseResponse(raw)
      })(),
      new Promise<never>((_, reject) => {
        timer = setTimeout(() => reject(new Error("timeout")), TCP_TIMEOUT_MS)
      }),
    ])
  } finally {
    clearTimeout(timer)
    await socket.close().catch(() => undefined)
  }
}

/** The edge check of the Worker: EDGE_CHECK_URL (an https URL an edge serves, the one the probe device uses too) and what its answer must contain; null when unset or not an https URL. */
function edgeCheck(env: Env): { host: string; path: string; expect: string } | null {
  if (!env.EDGE_CHECK_URL) return null
  try {
    const u = new URL(env.EDGE_CHECK_URL)
    if (u.protocol === "https:" && u.port === "")
      return { host: u.hostname, path: u.pathname + u.search, expect: env.EDGE_EXPECT ?? "" }
  } catch {
    /* falls through */
  }
  console.error("status: EDGE_CHECK_URL is not an https URL on the default port; edges are checked by TCP connect")
  return null
}

/** The nodes to ask this minute: all while they fit in a run, else one of each role in every region, then those the server has not heard from. */
export function firstNodes(nodes: StatusNode[], quiet: Set<string>): StatusNode[] {
  if (nodes.length <= MAX_NODES_A_RUN) return nodes
  const one = nodes.filter((n, i) => nodes.findIndex((o) => o.role === n.role && o.region === n.region) === i)
  return [...one, ...nodes.filter((n) => quiet.has(n.id) && !one.includes(n))].slice(0, MAX_NODES_A_RUN)
}

/**
 * The cron Worker's own vantage point, after its own internet check (rule 2): plain HTTP fetches of the CHECKS targets, and one check
 * per managed node (the server's inventory). An edge is asked over TLS for the name it serves (EDGE_CHECK_URL), at the node's own
 * address: valid certificate, a 2xx answer holding EDGE_EXPECT; without EDGE_CHECK_URL it is a TCP connect. A relay is a TCP connect
 * only: its certificate is private (self-signed, its identity is the key the signed relay set pins) and a Worker's connect() judges
 * certificates against public CAs only, with no way to pin a key or skip validation (README "What the Worker checks"), so it could not
 * tell a healthy relay from a broken one by the handshake. The probe device checks the relay's pin and its 401 body.
 */
export async function cloudflareReport(
  env: Env,
  { cat, nodes, quiet = new Set() }: { cat: Catalog; nodes: StatusNode[]; quiet?: Set<string> },
  tcp: Tcp = workerTcp,
  https: Https = workerHttps,
): Promise<Parsed> {
  const internet = () =>
    fetch(env.NET_CHECK_URL ?? "", { signal: AbortSignal.timeout(5000) }).then(
      (r) => {
        void r.body?.cancel()
        return r.ok
      },
      () => false,
    )
  let netOk = await internet()
  const results: Reported = {}
  let maintenance: Parsed["maintenance"]
  if (netOk) {
    let checks: { unit: string; url: string; expect?: string; redirect?: boolean }[] = []
    try {
      checks = JSON.parse(env.CHECKS ?? "[]")
    } catch {
      /* a malformed CHECKS secret means this vantage reports nothing; the other vantage points still decide */
    }
    const known = unitIds(cat)
    await Promise.all(
      checks
        .filter((c) => known.has(c.unit))
        .map(async (c) => {
          const start = Date.now()
          try {
            const res = await fetch(c.url, { signal: AbortSignal.timeout(10_000), redirect: "manual" })
            const read = c.unit === "api_read",
              refused = read && res.status === 503
            const text = c.expect || refused ? await bodyHead(res) : ""
            const ok =
              res.status >= 200 && res.status < (c.redirect ? 400 : 300) && (!c.expect || text.includes(c.expect))
            results[c.unit] = [ok ? 1 : 0, Date.now() - start, ok ? undefined : `status ${res.status}`]
            if (read) maintenance = ok ? null : refused ? notice(text) : undefined
          } catch (e) {
            results[c.unit] = [0, Date.now() - start, e instanceof Error ? e.name : "error"]
          }
        }),
    )
    const edge = edgeCheck(env)
    const ask = async (list: StatusNode[]) => {
      for (let i = 0; i < list.length; i += TCP_PARALLEL)
        // a Worker may hold only a few outbound connections open at once
        await Promise.all(
          list.slice(i, i + TCP_PARALLEL).map(async (n) => {
            const start = Date.now()
            try {
              if (n.role === "edge" && edge) {
                const { status, body } = await https(n.host, EDGE_HTTPS_PORT, edge.host, edge.path)
                const ok = status >= 200 && status < 300 && body.includes(edge.expect)
                results[nodeUnitId(n)] = [
                  ok ? 1 : 0,
                  Date.now() - start,
                  ok ? undefined : status < 200 || status >= 300 ? `status ${status}` : "unexpected content",
                ]
              } else {
                await tcp(n.host, n.tcp_port)
                results[nodeUnitId(n)] = [1, Date.now() - start]
              }
            } catch (e) {
              results[nodeUnitId(n)] = [0, Date.now() - start, e instanceof Error ? e.message.slice(0, 160) : "error"]
            }
          }),
        )
    }
    const first = firstNodes(nodes, quiet)
    await ask(first)
    const alike = (n: StatusNode) => nodes.filter((o) => o.role === n.role && o.region === n.region),
      asked = (n: StatusNode) => results[nodeUnitId(n)]
    await ask(
      [
        ...new Set(
          first
            .filter((n) => asked(n)[0] === 0 && !alike(n).some((o) => asked(o)?.[0] === 1))
            .flatMap((n) =>
              alike(n)
                .filter((o) => !asked(o))
                .slice(0, SECOND_LOOKS),
            ),
        ),
      ].slice(0, MAX_NODES_A_RUN),
    )
    // The rest count as their region does: the server's summary says when one of them alone is quiet, and then it is asked by name.
    for (const n of nodes)
      if (!asked(n)) {
        const seen = alike(n).map(asked).filter(Boolean)
        if (seen.length) results[nodeUnitId(n)] = seen.find((x) => x[0] === 1) ?? seen[0]
      }
    if (Object.values(results).some((r) => r[0] === 0) && !(netOk = await internet()))
      for (const unit of Object.keys(results)) delete results[unit] // a drop during the run must not read as an outage (rule 2)
  }
  return {
    vantage: "cloudflare",
    probeTs: Date.now(),
    netOk,
    build: "worker",
    results,
    maintenance: netOk ? maintenance : undefined,
  }
}
