import type { Catalog, Env } from "./types.ts"
import { loadCatalog, unitIds, type Reported } from "./store.ts"
import { loadNodes, nodeUnitId } from "./nodes.ts"

const SKEW_MS = 120_000
const hex = (s: string) => Uint8Array.from(s.match(/../g) ?? [], (b) => parseInt(b, 16))

export async function sign(key: string, message: string): Promise<string> {
  const k = await crypto.subtle.importKey("raw", new TextEncoder().encode(key), { name: "HMAC", hash: "SHA-256" }, false, ["sign"])
  const mac = new Uint8Array(await crypto.subtle.sign("HMAC", k, new TextEncoder().encode(message)))
  return [...mac].map((b) => b.toString(16).padStart(2, "0")).join("")
}

export interface Parsed { vantage: string; probeTs: number; netOk: boolean; build: string; results: Reported }

type Signed = { vantage: string; ts: number; data: Record<string, unknown>; cat: Catalog }

/** A signed write is `HMAC-SHA256(vantage key, "<vantage>\n<timestamp>\n<body>")` in x-status-signature, from a declared vantage with a key and a timestamp within SKEW_MS. */
export async function verifySigned(env: Env, request: Request, body: string, now: number): Promise<Signed | string> {
  let keys: Record<string, string>
  let data: Record<string, unknown>
  try { keys = JSON.parse(env.PROBE_KEYS) ; data = JSON.parse(body) } catch { return "bad request" }
  if (!data || typeof data !== "object" || Array.isArray(data)) return "bad request"
  const vantage = data.vantage
  const cat = await loadCatalog(env.DB)
  if (typeof vantage !== "string" || !cat.vantages.includes(vantage) || !keys[vantage]) return "unknown vantage"
  if (typeof data.ts !== "number" || Math.abs(now - data.ts) > SKEW_MS) return "stale timestamp"
  const key = await crypto.subtle.importKey("raw", new TextEncoder().encode(keys[vantage]), { name: "HMAC", hash: "SHA-256" }, false, ["verify"])
  const sig = request.headers.get("x-status-signature") ?? ""
  if (!/^[0-9a-f]{64}$/.test(sig) || !(await crypto.subtle.verify("HMAC", key, hex(sig), new TextEncoder().encode(`${vantage}\n${data.ts}\n${body}`)))) return "bad signature"
  return { vantage, ts: data.ts, data, cat }
}

/** A probe write: a signed body with the results of this minute. Returns the parsed body or an error. */
export async function verifyProbe(env: Env, request: Request, body: string, now: number): Promise<Parsed | string> {
  const signed = await verifySigned(env, request, body, now)
  if (typeof signed === "string") return signed
  const { vantage, ts, data, cat } = signed
  if (typeof data.net_ok !== "boolean") return "bad request" // a signed alert post replayed here carries no net_ok: it must not become a no-internet heartbeat
  const results: Reported = {}
  const known = unitIds(cat)
  if (data.net_ok === true && Array.isArray(data.results)) {
    for (const r of data.results.slice(0, 500)) {
      if (r && typeof r.unit === "string" && known.has(r.unit) && typeof r.ok === "boolean")
        results[r.unit] = [r.ok ? 1 : 0, Math.max(0, Math.round(Number(r.ms) || 0)), typeof r.error === "string" ? r.error.slice(0, 160) : undefined]
    }
  }
  return { vantage, probeTs: ts, netOk: data.net_ok === true, build: typeof data.build === "string" ? data.build : "", results }
}

/** A probe host asks which managed nodes to check: the same signature as a report, over `<vantage>\n<timestamp>\nnodes`, in headers. Returns the vantage name or an error. */
export async function verifyNodesRequest(env: Env, request: Request, now: number): Promise<{ vantage: string } | string> {
  const vantage = request.headers.get("x-status-vantage") ?? "", ts = Number(request.headers.get("x-status-ts"))
  let keys: Record<string, string>
  try { keys = JSON.parse(env.PROBE_KEYS) } catch { return "bad request" }
  if (!(await loadCatalog(env.DB)).vantages.includes(vantage) || !keys[vantage]) return "unknown vantage"
  if (!Number.isFinite(ts) || Math.abs(now - ts) > SKEW_MS) return "stale timestamp"
  const key = await crypto.subtle.importKey("raw", new TextEncoder().encode(keys[vantage]), { name: "HMAC", hash: "SHA-256" }, false, ["verify"])
  const sig = request.headers.get("x-status-signature") ?? ""
  if (!/^[0-9a-f]{64}$/.test(sig) || !(await crypto.subtle.verify("HMAC", key, hex(sig), new TextEncoder().encode(`${vantage}\n${ts}\nnodes`)))) return "bad signature"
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

/** Something accepts TCP connections at host:port, or this rejects. */
export type Tcp = (host: string, port: number) => Promise<void>
const TCP_TIMEOUT_MS = 5000
const TCP_PARALLEL = 4
const workerTcp: Tcp = async (host, port) => {
  const { connect } = await import("cloudflare:sockets") // only the Workers runtime has it
  const socket = connect({ hostname: host, port })
  let timer: ReturnType<typeof setTimeout> | undefined
  try {
    await Promise.race([socket.opened, new Promise((_, reject) => { timer = setTimeout(() => reject(new Error("timeout")), TCP_TIMEOUT_MS) })])
  } finally {
    clearTimeout(timer)
    await socket.close().catch(() => undefined)
  }
}

/**
 * The cron Worker's own vantage point, after its own internet check (rule 2): plain HTTP fetches of the CHECKS targets, and a TCP
 * connect to every managed node (the server's inventory). A Worker cannot honestly say more about a node: a relay's certificate is
 * private (pinned by the probe device, which also checks the 401 body) and an edge answers only for the names it serves, so
 * "the port accepts connections" is what this vantage votes on; the probe device's full check votes beside it.
 */
export async function cloudflareReport(env: Env, tcp: Tcp = workerTcp): Promise<Parsed> {
  const internet = () => fetch(env.NET_CHECK_URL ?? "", { signal: AbortSignal.timeout(5000) }).then((r) => { void r.body?.cancel(); return r.ok }, () => false)
  let netOk = await internet()
  const results: Reported = {}
  if (netOk) {
    let checks: { unit: string; url: string; expect?: string; redirect?: boolean }[] = []
    try { checks = JSON.parse(env.CHECKS ?? "[]") } catch { /* a malformed CHECKS secret means this vantage reports nothing; the other vantage points still decide */ }
    const known = unitIds(await loadCatalog(env.DB))
    await Promise.all(checks.filter((c) => known.has(c.unit)).map(async (c) => {
      const start = Date.now()
      try {
        const res = await fetch(c.url, { signal: AbortSignal.timeout(10_000), redirect: "manual" })
        const text = c.expect ? await bodyHead(res) : ""
        const ok = (res.status >= 200 && res.status < (c.redirect ? 400 : 300)) && (!c.expect || text.includes(c.expect))
        results[c.unit] = [ok ? 1 : 0, Date.now() - start, ok ? undefined : `status ${res.status}`]
      } catch (e) {
        results[c.unit] = [0, Date.now() - start, e instanceof Error ? e.name : "error"]
      }
    }))
    const nodes = await loadNodes(env.DB)
    for (let i = 0; i < nodes.length; i += TCP_PARALLEL) { // a Worker may hold only a few outbound connections open at once
      await Promise.all(nodes.slice(i, i + TCP_PARALLEL).map(async (n) => {
        const start = Date.now()
        try {
          await tcp(n.host, n.tcp_port)
          results[nodeUnitId(n)] = [1, Date.now() - start]
        } catch (e) {
          results[nodeUnitId(n)] = [0, Date.now() - start, e instanceof Error ? e.message.slice(0, 160) : "error"]
        }
      }))
    }
    if (Object.values(results).some((r) => r[0] === 0) && !(netOk = await internet())) for (const unit of Object.keys(results)) delete results[unit] // a drop during the run must not read as an outage (rule 2)
  }
  return { vantage: "cloudflare", probeTs: Date.now(), netOk, build: "worker", results }
}
