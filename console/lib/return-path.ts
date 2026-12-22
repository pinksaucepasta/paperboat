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
