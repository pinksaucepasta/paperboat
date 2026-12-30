/* A list with page numbers, as the server pages it by offset. Nothing here needs the browser: page files read it too. */

/** Rows on one page of a list with page numbers. */
export const listPageSize = 50

export type OffsetPage<T> = { items: T[]; total: number; page: number }

type Answer = { items: unknown[]; pagination: { total: number; next_offset?: number | null } }

/** The query for page `page`, added to a path that may already have one. */
export const pagePath = (path: string, page = 1, size = listPageSize) =>
  `${path}${path.includes("?") ? "&" : "?"}limit=${size}&offset=${(page - 1) * size}`

/** What the server's answer keeps as page `page`; the server prefetch seeds page 1 with it too. */
export const asPage = (answer: unknown, page = 1) => {
  const { items, pagination } = answer as Answer
  return { items, total: pagination.total, page }
}

/** For a prefetch of a list shown whole: its rows, or nothing when more follow (the browser reads them all). */
export const wholeList = (answer: unknown) => {
  const { items, pagination } = answer as Answer
  return pagination.next_offset == null ? items : undefined
}
