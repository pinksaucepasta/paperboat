/**
 * What this app's server says about usage statistics. They go only to the PostHog
 * project an admin set on the server. Until the server's answer is read, none are sent. (Error reports go to the
 * tracker this installation's settings name, and nowhere without one: lib/sentry-options.ts.)
 */
export type ServerReporting = { features: string[]; usage_statistics?: { host: string; key: string } }

let known: Promise<ServerReporting | null> | undefined
let askedAt = 0
/** An open tab follows what an admin changes. */
const freshMs = 5 * 60_000

async function read(): Promise<ServerReporting> {
  const response = await fetch("/api/v1/client-configuration", { signal: AbortSignal.timeout(5_000) })
  const { data } = (await response.json()) as { data?: ServerReporting }
  if (!response.ok || !data?.features) throw new Error("the server's configuration could not be read")
  return data
}

/** Null while the server cannot be asked; the next call asks again. */
export function serverReporting(): Promise<ServerReporting | null> {
  if (Date.now() - askedAt > freshMs) known = undefined
  if (!known) askedAt = Date.now()
  known ??= read().catch(() => {
    known = undefined
    return null
  })
  return known
}
