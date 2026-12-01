import { isFinalRefusal } from "@/lib/api"

/**
 * What a view of a query shows. Data stays through any refetch, a failed one included (a refusal
 * retrying cannot fix replaces it). A failed read that left nothing to show keeps showing the
 * failure while it is tried again. Placeholders are only for the first answer: react-query reports
 * "pending" again on every refetch of a query without data, so `isPending` alone brings them back.
 */
export function loadState(query: {
  data: unknown
  error: unknown
  errorUpdateCount: number
}): "loading" | "failed" | "ready" {
  if (isFinalRefusal(query.error)) return "failed"
  if (query.data !== undefined) return "ready"
  return query.errorUpdateCount > 0 ? "failed" : "loading"
}
