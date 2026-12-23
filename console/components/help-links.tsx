"use client"

import { BookOpenIcon, LifebuoyIcon, PulseIcon } from "@phosphor-icons/react"
import { createContext, useContext } from "react"
import { helpLinks } from "@/lib/help-links"

/** Where the status page is; the server knows it (lib/status-url.ts). */
export const StatusUrl = createContext<string | null>(null)

/** Docs, support and status, in the account menu and ⌘K; one whose address is not configured is left out. The NEXT_PUBLIC_ names are read literally so the build inlines them. */
export function useHelp() {
  const { docsHref, supportHref } = helpLinks(process.env.NEXT_PUBLIC_PAPERBOAT_DOCS_URL, process.env.NEXT_PUBLIC_PAPERBOAT_SUPPORT_EMAIL)
  const status = useContext(StatusUrl)
  return [
    { id: "docs", title: "Docs", words: "help documentation guide manual", icon: BookOpenIcon, href: docsHref },
    { id: "support", title: "Support", words: "help contact email mail bug", icon: LifebuoyIcon, href: supportHref },
    { id: "status", title: "Status", words: "help outage incident uptime", icon: PulseIcon, href: status },
  ].flatMap(({ href, ...entry }) => (href ? [{ ...entry, href, page: !href.startsWith("mailto:") }] : []))
}
