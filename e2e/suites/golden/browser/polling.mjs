// G-30: what an idle page may request. One request per row is a bug; one shared poll of the whole list is not.
// A path with an id in it (a uuid, a long hex string, a number of 3+ digits, any 8+ character token with a digit) belongs
// to one row; the paths of one shape (ids replaced) add up. A path without one is shared by every row: it may be
// polled about every POLL_EVERY seconds, plus a few for the page's own start, however long the window was.
export const POLL_EVERY = 3
export const SLACK = 3
const ID = /^(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f-]{4,}|[0-9a-f]{12,}|\d{3,}|(?=[^/]*\d)[A-Za-z0-9_-]{8,})$/i

export const shape = (path) => path.split("/").map((part) => (ID.test(part) ? ":id" : part)).join("/")

// counted: [[path, times]]; rows: how many rows the page shows; seconds: how long it was watched. -> the problems.
export function judgePolling(counted, rows, seconds) {
  const problems = []
  const perRow = new Map()
  for (const [path, count] of counted) {
    const key = shape(path)
    if (key.includes(":id")) {
      perRow.set(key, (perRow.get(key) ?? 0) + count)
      continue
    }
    const allowed = Math.floor(seconds / POLL_EVERY) + SLACK
    if (count > allowed) problems.push(`${path} was fetched ${count} times in ${Math.round(seconds)}s, a shared poll faster than every ${POLL_EVERY}s (at most ${allowed})`)
  }
  for (const [key, count] of perRow) {
    if (rows >= 2 && count >= rows * 2 && count > 4) problems.push(`${key} was fetched ${count} times in ${Math.round(seconds)}s for ${rows} rows: a request per row`)
  }
  return problems
}
