// What the two apps' lib/server/control-plane.ts share.

/** The control plane's origin, from the app's environment variable of that name. */
export function serverOrigin(variable: string): string {
  const configured = process.env[variable]
  if (!configured) throw new Error(`${variable} is required`)
  const url = new URL(configured)
  if (url.protocol !== "http:" && url.protocol !== "https:") {
    throw new Error(`${variable} must use http or https`)
  }
  return url.origin
}

export function readCookie(header: string | null, name: string): string | undefined {
  for (const part of (header ?? "").split(";")) {
    const index = part.indexOf("=")
    if (index > 0 && part.slice(0, index).trim() === name) return part.slice(index + 1).trim()
  }
}
