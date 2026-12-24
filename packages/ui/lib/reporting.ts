/**
 * What this app's server says about usage statistics. A server with its own accounts is somebody's own: they go only to
 * the PostHog project its owner connected. Until the server's answer is read, none are sent. (Error reports go to the
 * tracker this installation's settings name, and nowhere without one: lib/sentry-options.ts.)
 */
export type ServerReporting = { features: string[]; usage_statistics?: { host: string; key: string } }

let known: Promise<ServerReporting | null> | undefined

async function read(): Promise<ServerReporting> {
  const response = await fetch("/api/v1/client-configuration", { signal: AbortSignal.timeout(5_000) })
  const { data } = (await response.json()) as { data?: ServerReporting }
  if (!response.ok || !data?.features) throw new Error("the server's configuration could not be read")
  return data
}

/** Null while the server cannot be asked; the next call asks again. */
export function serverReporting(): Promise<ServerReporting | null> {
  known ??= read().catch(() => {
    known = undefined
    return null
  })
  return known
}
