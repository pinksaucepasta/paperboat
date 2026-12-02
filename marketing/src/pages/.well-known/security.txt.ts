/** RFC 9116: where to report a vulnerability. Expires must be under a year away, so each build moves it. */
import type { APIRoute } from "astro"
import { sourceUrl } from "../../site"

export const GET: APIRoute = ({ site }) => {
  const expires = new Date(Date.now() + 180 * 24 * 3600 * 1000).toISOString()
  const lines = [
    `Contact: ${sourceUrl}/security/advisories/new`,
    `Expires: ${expires}`,
    `Policy: ${new URL("/security/", site).href}`,
    "Preferred-Languages: en",
    `Canonical: ${new URL("/.well-known/security.txt", site).href}`,
  ]
  return new Response(`${lines.join("\n")}\n`, { headers: { "Content-Type": "text/plain" } })
}
