/**
 * One page of a server list: its rows, and where the next page starts (a cursor, or for a list with page numbers an
 * offset).
 */
export type ServerPage<T> = {
  items: T[] | null
  next_cursor?: string
  pagination?: { next_offset?: number | null }
}

/** 100,000 rows at the server's largest page: a list that long fails with a sentence instead of being cut. */
const pageLimit = 500

/**
 * Every row of a server list, page after page. `read` asks for one page, with `at` added to its query. It never cuts:
 * a list that does not move on, or does not end, fails.
 */
export async function allItems<T>(read: (at: Record<string, string>) => Promise<ServerPage<T>>): Promise<T[]> {
  const items: T[] = []
  let at: Record<string, string> = {}
  for (let page = 0; page < pageLimit; page++) {
    const result = await read({ limit: "200", ...at })
    const rows = result.items ?? []
    items.push(...rows)
    const offset = result.pagination?.next_offset
    const next: Record<string, string> | undefined = result.next_cursor
      ? { cursor: result.next_cursor }
      : offset != null
        ? { offset: String(offset) }
        : undefined
    if (!next) return items
    if (!rows.length || (next.cursor ?? next.offset) === (at.cursor ?? at.offset)) {
      throw new Error("This list could not be read to its end. Reload the page.")
    }
    at = next
  }
  throw new Error("This list is too long to load here.")
}
