import type { Count } from "@/lib/last-count"

/** The row counts in the `pb-rows` cookie (packages/ui/lib/last-count.ts); the browser writes it, so anything else in it is left out. */
export function countsIn(cookie: string | undefined): [string, Count][] {
  try {
    const counts: unknown = JSON.parse(cookie ?? "[]")
    if (!Array.isArray(counts)) return []
    return counts.filter(
      (one): one is [string, Count] =>
        Array.isArray(one) &&
        typeof one[0] === "string" &&
        (typeof one[1] === "string" ? /^\d+(\.\d+)*$/.test(one[1]) : Number.isInteger(one[1]) && one[1] >= 0),
    )
  } catch {
    return []
  }
}
