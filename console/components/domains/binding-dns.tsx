"use client"

import Link from "next/link"
import { DnsHealth } from "@/components/domains/dns-records"
import { useApiQuery, useWorkspace } from "@/lib/api"
import { isUnder } from "@/lib/domains"
import { workspaceDomainsQuery } from "@/lib/workspace-domains"

/**
 * The DNS badge of a tunnel's own domain: its entry in the Domains list (the same name, or the entry it sits
 * under: the longest one), so the status is the list's. Without an entry it offers to add the domain there.
 * Healthy DNS says nothing: a badge on this name alone would make the others beside it look broken.
 */
export function BindingDns({ hostname }: { hostname: string }) {
  const workspace = useWorkspace()
  const list = useApiQuery({ ...workspaceDomainsQuery(workspace?.id ?? ""), enabled: Boolean(workspace) })
  if (!list.data) return null
  const name = hostname.replace(/^\*\./, "")
  const entry = list.data
    .filter((domain) => isUnder(name, domain.hostname))
    .sort((a, b) => b.hostname.length - a.hostname.length)[0]
  if (entry?.dns_health === "healthy") return null
  return (
    <Link
      href="/network/domains#domains"
      aria-label={entry ? `DNS records of ${entry.hostname}` : `Add ${name} on the Network page`}
      className="shrink-0 rounded-full text-xs whitespace-nowrap outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
    >
      {entry ? (
        <DnsHealth health={entry.dns_health} />
      ) : (
        <span data-dns-not-added className="text-muted-foreground underline-offset-2 hover:underline">
          Add to domains
        </span>
      )}
    </Link>
  )
}
