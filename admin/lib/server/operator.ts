import "server-only"
import { cookies, headers } from "next/headers"
import type { Operator } from "@/lib/api"
import { consoleClientIpHeaders } from "@/lib/client-ip"
import { countsIn } from "@/lib/counts-cookie"
import { adminOrigin, controlPlaneFetch, sessionCookie } from "@/lib/server/control-plane"

/** Who opens the panel and how long its lists were last time. Without an answer the browser asks, and says what is wrong. */
export async function readVisitor(): Promise<{ operator?: Operator; counts: [string, number][] }> {
  const jar = await cookies()
  const counts = countsIn(jar.get("pb-rows")?.value)
  const session = jar.get(sessionCookie)?.value
  const asked = await headers()
  // A page fetched ahead or opened by a click: the browser holds the operator already.
  if (!session || asked.get("sec-fetch-dest") === "empty") return { counts }
  try {
    const response = await controlPlaneFetch("/v1/operator/me", {
      headers: {
        accept: "application/json",
        origin: adminOrigin(),
        cookie: `${sessionCookie}=${session}`,
        ...consoleClientIpHeaders(asked),
      },
      signal: AbortSignal.timeout(3_000),
    })
    if (!response.ok) return { counts }
    return { operator: ((await response.json()) as { data?: Operator }).data, counts }
  } catch {
    return { counts }
  }
}
