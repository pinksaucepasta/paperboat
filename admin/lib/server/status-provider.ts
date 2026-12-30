import "server-only"

/**
 * The one server-side interface the panel's Status section uses for the public status page. Today the page is ours (status/, a
 * Cloudflare Pages Functions API); a hosted provider (incident.io, Atlassian Statuspage) means a different implementation of
 * this type and nothing else in the panel changes.
 */
export type StatusProvider = {
  /** False when the panel has no status page connected: the section says so and never errors. */
  configured(): boolean
  state(): Promise<unknown>
  /** `key` makes a retried write a no-op: the same key returns the first result instead of a second incident and a second mail. */
  createIncident(input: unknown, key?: string): Promise<unknown>
  updateIncident(id: string, input: unknown, key?: string): Promise<unknown>
  createMaintenance(input: unknown): Promise<unknown>
  cancelMaintenance(id: string): Promise<unknown>
  /** Everything wrong with our own production, which the same service collects (never on the public page). */
  problems(): Promise<unknown>
  muteProblem(seq: string, input: unknown): Promise<unknown>
}

export class StatusProviderError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message)
  }
}

/** Our own status API: STATUS_API_URL (the page's origin) with the admin bearer token STATUS_ADMIN_TOKEN. */
export const ownStatusProvider: StatusProvider = (() => {
  const base = () => process.env.STATUS_API_URL
  const token = () => process.env.STATUS_ADMIN_TOKEN
  async function call(path: string, method: "GET" | "POST", body?: unknown, key?: string) {
    let res: Response
    try {
      res = await fetch(new URL(`/api/admin/${path}`, base()), {
        method,
        headers: {
          authorization: `Bearer ${token()}`,
          "content-type": "application/json",
          ...(key ? { "idempotency-key": key } : {}),
        },
        body: body === undefined ? undefined : JSON.stringify(body),
        cache: "no-store",
        signal: AbortSignal.timeout(15_000),
      })
    } catch {
      throw new StatusProviderError(502, "The status service did not answer.")
    }
    const parsed = (await res.json().catch(() => ({}))) as { error?: string }
    if (!res.ok)
      throw new StatusProviderError(
        res.status === 401 ? 502 : res.status,
        parsed.error ?? "The status service couldn’t finish that request. Try again.",
      )
    return parsed
  }
  return {
    configured: () => Boolean(token() && URL.canParse(base() ?? "")), // a garbage address reads as "not set up", never as an error
    state: () => call("state", "GET"),
    createIncident: (input, key) => call("incidents", "POST", input, key),
    updateIncident: (id, input, key) => call(`incidents/${encodeURIComponent(id)}/updates`, "POST", input, key),
    createMaintenance: (input) => call("maintenance", "POST", input),
    cancelMaintenance: (id) => call(`maintenance/${encodeURIComponent(id)}/cancel`, "POST", {}),
    problems: () => call("problems", "GET"),
    muteProblem: (seq, input) => call(`problems/${encodeURIComponent(seq)}/mute`, "POST", input),
  }
})()

export const statusProvider: StatusProvider = ownStatusProvider
