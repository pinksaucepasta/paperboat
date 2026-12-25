import { useEffect, useSyncExternalStore } from "react"

const inAddress = () => window.location.hash.startsWith("#token=")
let linkToken: string | undefined

/** The token after the link's #, which browsers send to no server; kept for this visit, past its removal from the address. */
export function readToken(): string {
  if (inAddress()) linkToken = new URLSearchParams(window.location.hash.slice(1)).get("token") ?? ""
  return linkToken ?? ""
}

/** It is a secret, so it leaves the address bar and the history at once. */
export function hideToken() {
  if (inAddress()) window.history.replaceState(null, "", window.location.pathname)
}

/** The one-time link's token; undefined until the browser has the page, "" when the address has none. */
export function useLinkToken(): string | undefined {
  const token = useSyncExternalStore(
    () => () => {},
    readToken,
    () => undefined,
  )
  useEffect(hideToken, [token])
  return token
}
