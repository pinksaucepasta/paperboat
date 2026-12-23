"use client"

import { useParams, usePathname } from "next/navigation"
import { useEffect } from "react"
import { meQuery, optionalMeQuery, useApiQuery } from "@/lib/api"
import { pageleave, pageview, routePath } from "@/lib/analytics"

/** `guests`: some of the pages (/terminal/{id}) may be opened signed out; they send nothing and are not sent to sign-in. Elsewhere the account is the one the page itself reads. Sends the console's `$pageview` for each page (route template, no ids) and `$pageleave` when it is left. Renders nothing. */
export function AnalyticsPageviews({ guests = false }: { guests?: boolean }) {
  const member = useApiQuery({ ...meQuery, enabled: false }).data?.id
  const pathname = usePathname()
  const guest = guests && pathname.startsWith("/terminal/")
  const visitor = useApiQuery({ ...optionalMeQuery, enabled: guest }).data?.id
  const account = guest ? visitor : member
  const params = useParams()
  const route = routePath(pathname, params)
  useEffect(() => {
    if (!account) return
    pageview(account, route, firstView ? document.referrer : undefined)
    firstView = false
    const leave = () => pageleave(account)
    window.addEventListener("pagehide", leave)
    return () => {
      window.removeEventListener("pagehide", leave)
      leave()
    }
  }, [account, route])
  return null
}

let firstView = true
