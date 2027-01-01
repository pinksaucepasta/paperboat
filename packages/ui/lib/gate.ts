// What the two apps' proxy.ts share.

/** Whether a path is in the list. An entry is the whole path, or, ending in "*", the start of it. */
export const isOpenPath = (pathname: string, open: readonly string[]) =>
  open.some((entry) => (entry.endsWith("*") ? pathname.startsWith(entry.slice(0, -1)) : pathname === entry))

type Address = { pathname: string; search: string }

/** The request's headers with the page's address in x-pb-path, for what the server renders. */
export function headersWithPath(headers: Headers, { pathname, search }: Address): Headers {
  const named = new Headers(headers)
  named.set("x-pb-path", pathname + search)
  return named
}

/** The sign-in page's address, which returns to the page that was asked for. */
export function signInUrl(signInPage: string, base: string | URL, { pathname, search }: Address): URL {
  const url = new URL(signInPage, base)
  if (pathname !== "/") url.searchParams.set("return_to", pathname + search)
  return url
}
