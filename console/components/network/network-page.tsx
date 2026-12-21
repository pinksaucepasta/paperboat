"use client"

import { useWorkspace } from "@/lib/api"
import { Addresses } from "@/components/network/addresses"
import { DomainList } from "@/components/domains/domain-list"
import { PortNames } from "@/components/network/port-names"
import { RegionsSection } from "@/components/network/regions-section"
import { RoutingSection } from "@/components/network/routing-section"

/*
 * Your own regions (each opens to its edges and relays), how your traffic uses them, your default addresses,
 * your own domains and port names. Users see regions, never Paperboat's nodes, so Paperboat's own regions are
 * not listed anywhere here. A relay carries what can't go directly (it never sees inside the encryption); an edge
 * is where your tunnels and previews meet the internet (browser HTTPS ends there).
 */
export function NetworkPage() {
  const workspace = useWorkspace()

  return (
    <div className="flex flex-col gap-10">
      <RegionsSection workspace={workspace} />
      <RoutingSection workspace={workspace} />
      <Addresses />
      <DomainList />
      <PortNames />
    </div>
  )
}
