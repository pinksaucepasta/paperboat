import { isFinalRefusal } from "@/lib/api"

/**
 * What a view of a query shows: data stays through any refetch, a failed read with nothing to show stays failed while
 * retried, and placeholders are only for the first answer (`isPending` alone would bring them back).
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
