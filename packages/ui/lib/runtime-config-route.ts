import { createHash } from "node:crypto"
import { configFromEnv, configScript } from "@/lib/runtime-config"

/** app/runtime-config.js of the console and the admin panel: the public settings for the browser, loaded before anything else. */
export function GET(request: Request): Response {
  // Reading the request first keeps the answer out of the build's prerender: it is this installation's.
  const seen = request.headers.get("if-none-match")
  const body = configScript(configFromEnv(process.env))
  const etag = `"${createHash("sha256").update(body).digest("base64url")}"`
  const headers = { "content-type": "text/javascript; charset=utf-8", "cache-control": "private, no-cache", etag }
  return seen?.includes(etag) ? new Response(null, { status: 304, headers }) : new Response(body, { headers })
}
