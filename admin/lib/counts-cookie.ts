/** The row counts in the `pb-rows` cookie (packages/ui/lib/last-count.ts); the browser writes it, so anything else in it is left out. */
export function countsIn(cookie: string | undefined): [string, number][] {
  try {
    const counts: unknown = JSON.parse(cookie ?? "[]")
    if (!Array.isArray(counts)) return []
    return counts.filter(
      (one): one is [string, number] =>
        Array.isArray(one) && typeof one[0] === "string" && Number.isInteger(one[1]) && one[1] >= 0,
    )
  } catch {
    return []
  }
}
