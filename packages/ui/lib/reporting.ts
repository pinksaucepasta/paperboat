/**
 * What this app's server says about reporting. A server with its own accounts is somebody's own: nothing of it is sent
 * to us, and usage statistics go only to the PostHog project its owner connected. Until the server's answer is read,
 * nothing is sent anywhere.
 */
export type ServerReporting = { features: string[]; usage_statistics?: { host: string; key: string } }

let known: Promise<ServerReporting | null> | undefined

async function read(): Promise<ServerReporting> {
  // In the browser through the app's own relay; in its server process, at the server it is set up with.
  const url =
    typeof window === "undefined"
      ? `${process.env.PAPERBOAT_SERVER_URL || process.env.ADMIN_PAPERBOAT_SERVER_URL}/v1/client-configuration`
      : "/api/v1/client-configuration"
  const response = await fetch(url, { signal: AbortSignal.timeout(5_000) })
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

/** Whether errors and statistics of this installation may come to us: only on the hosted service. */
export const reportsToUs = () => serverReporting().then((server) => server !== null && !server.features.includes("own_accounts"))
