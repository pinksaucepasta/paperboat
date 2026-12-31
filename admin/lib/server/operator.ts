import "server-only"
import { cookies, headers } from "next/headers"
import type { Operator } from "@/lib/api"
import { consoleClientIpHeaders } from "@/lib/client-ip"
import { countsIn } from "@/lib/counts-cookie"
import type { Count } from "@/lib/last-count"
import { firstReads } from "@/lib/first-reads"
import { adminOrigin, controlPlaneFetch, sessionCookie } from "@/lib/server/control-plane"

/** An answer of the server, under the key of the query that asks for it in the browser. */
export type Read = { key: string[]; data: unknown }

/** Who opens the panel, how long its lists were last time and what the page needs first. Without an answer the browser asks, and says what is wrong. */
export async function readVisitor(): Promise<{
  operator?: Operator
  counts: [string, Count][]
  reads?: Read[]
  now: number
}> {
  const jar = await cookies()
  const now = Date.now()
  const counts = countsIn(jar.get("pb-rows")?.value)
  const session = jar.get(sessionCookie)?.value
  const asked = await headers()
  // A page fetched ahead or opened by a click: the browser holds the operator already.
  if (!session || asked.get("sec-fetch-dest") === "empty") return { counts, now }
  const get = async <T>(path: string, timeout: number): Promise<T | undefined> => {
    try {
      const response = await controlPlaneFetch(path, {
        headers: {
          accept: "application/json",
          origin: adminOrigin(),
          cookie: `${sessionCookie}=${session}`,
          ...consoleClientIpHeaders(asked),
        },
        signal: AbortSignal.timeout(timeout),
      })
      return response.ok ? ((await response.json()) as { data?: T }).data : undefined
    } catch {
      return undefined
    }
  }
  const operator = await get<Operator>("/v1/operator/me", 3_000)
  if (operator?.mfa !== "verified") return { operator, counts, now }
  // proxy.ts passes the page's address on. A slow answer is not waited for: the page shows its placeholders.
  const reads = await Promise.all(
    firstReads(asked.get("x-pb-path") ?? "/", operator).map(async ({ key, path }) => ({
      key,
      data: await get(path, 1_000),
    })),
  )
  return { operator, counts, now, reads: reads.filter(({ data }) => data !== undefined) }
}
