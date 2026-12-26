import { createHmac } from "node:crypto"
import { isIP } from "node:net"

/**
 * G-02: the API limits sign-ins per client network, but it only sees the console host. The console
 * forwards the visitor's IP with an HMAC over "ip|unix-seconds" keyed by PAPERBOAT_CONSOLE_CLIENT_IP_KEY
 * (the same key the API holds); the API ignores the header without a valid, fresh signature.
 * The console and the admin panel (the same key) each sit behind their own Caddy, which replaces any X-Forwarded-For a
 * browser sends with the real peer, so the first entry is the visitor.
 */
export function consoleClientIpHeaders(
  headers: Headers,
  key: string | undefined = process.env.PAPERBOAT_CONSOLE_CLIENT_IP_KEY,
  nowMs: number = Date.now(),
): Record<string, string> {
  const secret = key?.trim()
  if (!secret) return {}
  const ip = (headers.get("x-forwarded-for") ?? "").split(",", 1)[0].trim()
  if (!isIP(ip)) return {}
  const stamp = Math.floor(nowMs / 1000).toString()
  const mac = createHmac("sha256", secret).update(`${ip}|${stamp}`).digest("hex")
  // The API names the browser of a sign-in and of a log line by this; without it, it would see this server's own.
  const agent = headers.get("user-agent")
  return {
    "x-paperboat-client-ip": ip,
    "x-paperboat-client-ip-signature": `${stamp}.${mac}`,
    ...(agent && { "user-agent": agent }),
  }
}
