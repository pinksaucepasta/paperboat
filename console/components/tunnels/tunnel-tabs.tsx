"use client"

import type { Machine } from "@/lib/api"
import { sections } from "@/lib/sections"
import { useListScope } from "@/components/list-toolbar"
import { pendingMachine } from "@/components/machine-shell"
import { PageTabs } from "@/components/page-tabs"

/** Tunnels | Previews, over both lists: on their own pages (keeping the picked machine) and in a machine's Tunnels tab. */
export function TunnelTabs({ value, machine }: { value: "tunnels" | "previews"; machine?: Machine }) {
  const { scope } = useListScope(machine)
  const base = machine ? `/machines/${encodeURIComponent(machine.id)}` : ""
  const picked = !machine && scope ? `?machine=${encodeURIComponent(scope)}` : ""
  return (
    <PageTabs
      label="Tunnels and previews"
      value={value}
      tabs={(["tunnels", "previews"] as const).map((id) => ({
        id,
        title: sections[id].title,
        // The prerendered shell doesn't know the machine yet: labels only, like the machine's own tabs.
        href: machine?.id === pendingMachine ? undefined : `${base}${sections[id].href}${picked}`,
      }))}
    />
  )
}
