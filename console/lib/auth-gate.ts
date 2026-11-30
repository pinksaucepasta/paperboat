/**
 * G-02: only a real page load may start a sign-in. The open app's RSC fetches, prefetches and server
 * actions used to be redirected to /auth/sign-in too, each minting a new WorkOS state, overwriting the
 * state cookie and spending the sign-in rate limit (16 per open tab).
 */
export function isDocumentNavigation(method: string, headers: Headers): boolean {
  if (method !== "GET" && method !== "HEAD") return false
  if (headers.has("rsc") || headers.has("next-router-prefetch") || headers.has("next-action")) return false
  const purpose = `${headers.get("purpose") ?? ""} ${headers.get("sec-purpose") ?? ""}`.toLowerCase()
  if (purpose.includes("prefetch") || purpose.includes("prerender")) return false
  const mode = headers.get("sec-fetch-mode")
  if (mode && mode !== "navigate") return false
  const dest = headers.get("sec-fetch-dest")
  if (dest && dest !== "document" && dest !== "iframe") return false
  return true
}
