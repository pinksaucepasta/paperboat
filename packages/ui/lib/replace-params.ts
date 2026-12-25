/** Changes the query string of the page on screen in place: no new entry in the history. */
export function replaceParams(change: (params: URLSearchParams) => void) {
  const url = new URL(window.location.href)
  change(url.searchParams)
  window.history.replaceState(null, "", url)
}
