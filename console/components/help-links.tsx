"use client"

import { BookOpenIcon, LifebuoyIcon, PulseIcon } from "@phosphor-icons/react"
import { clientConfigQuery, useApiQuery } from "@/lib/api"
import { publicConfig } from "@/lib/runtime-config"

/** Docs, support and status, in the account menu and ⌘K; one without an address is left out. */
export function useHelp() {
  const { support_email: email, status_url: status } = useApiQuery(clientConfigQuery).data ?? {}
  return [
    {
      id: "docs",
      title: "Docs",
      words: "help documentation guide manual",
      icon: BookOpenIcon,
      href: publicConfig().docsUrl,
    },
    {
      id: "support",
      title: "Support",
      words: "help contact email mail bug",
      icon: LifebuoyIcon,
      href: email && `mailto:${email}`,
    },
    { id: "status", title: "Status", words: "help outage incident uptime", icon: PulseIcon, href: status },
  ].flatMap(({ href, ...entry }) => (href ? [{ ...entry, href, page: !href.startsWith("mailto:") }] : []))
}
