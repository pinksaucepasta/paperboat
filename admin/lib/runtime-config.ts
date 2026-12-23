/**
 * The installation's public settings. The server reads them from its environment at run time and hands the browser exactly
 * these (app/runtime-config.js), so one build serves every installation. A value that is not valid is left out.
 */
export type PublicConfig = { sentryDsn?: string; sentryTracesSampleRate?: number }

/** An https URL without a password; a user name only where `user` says one belongs (a DSN's public key). */
function httpsUrl(raw: string | undefined, user = false): string | undefined {
  if (!raw) return undefined
  try {
    const url = new URL(raw)
    return url.protocol === "https:" && !url.password && (user || !url.username) ? raw : undefined
  } catch {
    return undefined
  }
}

/** Unset: the app's default. Anything that is not a number from 0 to 1 turns traces off. */
function rate(raw: string | undefined): number | undefined {
  if (raw === undefined || raw.trim() === "") return undefined
  const value = Number(raw)
  return Number.isFinite(value) && value >= 0 && value <= 1 ? value : 0
}

export function configFromEnv(env: Record<string, string | undefined>): PublicConfig {
  return {
    sentryDsn: httpsUrl(env.PAPERBOAT_SENTRY_DSN, true),
    sentryTracesSampleRate: rate(env.PAPERBOAT_SENTRY_TRACES_SAMPLE_RATE),
  }
}

declare global {
  var __PB_CONFIG__: PublicConfig | undefined
}

export const publicConfig = (): PublicConfig => (typeof window === "undefined" ? configFromEnv(process.env) : (window.__PB_CONFIG__ ?? {}))

/** The script the browser runs; `<` and the two line separators are escaped so no value can leave the string it is in. */
export const configScript = (config: PublicConfig) =>
  "window.__PB_CONFIG__=" + JSON.stringify(config).replaceAll("<", "\\u003c").replaceAll("\u2028", "\\u2028").replaceAll("\u2029", "\\u2029")
