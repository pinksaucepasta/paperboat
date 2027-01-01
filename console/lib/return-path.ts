/** Accepts only an in-app absolute path, so a return destination can never leave the console. */
export function safeReturnPath(value: string | null | undefined): string | undefined {
  if (!value || value.length > 1024) return
  if (!value.startsWith("/") || value.startsWith("//") || value.startsWith("/auth/")) return
  if (/[\\\s]/.test(value) || value.includes("..")) return
  try {
    const parsed = new URL(value, "http://console.invalid")
    if (parsed.origin !== "http://console.invalid") return
    return parsed.pathname + parsed.search
  } catch {
    return
  }
}

/** The code of the `pb` or phone sign-in that a return path leads to. */
export const userCodeOf = (path: string | undefined) =>
  path?.startsWith("/cli/authorize?")
    ? /^[A-Za-z0-9-]{1,32}$/.exec(new URLSearchParams(path.slice(path.indexOf("?"))).get("code") ?? "")?.[0]
    : undefined
