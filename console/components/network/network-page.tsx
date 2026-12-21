"use client"

import { useWorkspace } from "@/lib/api"
import { networkTabs } from "@/lib/sections"
import { Addresses } from "@/components/network/addresses"
import { DomainList } from "@/components/domains/domain-list"
import { MachineTabs } from "@/components/machine-shell"
import { RegionsSection } from "@/components/network/regions-section"
import { RoutingSection } from "@/components/network/routing-section"
import { ServicesSection } from "@/components/services/services-view"

/*
 * The Network page's tabs, like the machine page's (a route each): Regions (your own regions, each opening to its
 * edges and relays, and how your traffic uses them), Addresses (the default addresses and your own domains) and
 * Services. Users see regions, never Paperboat's nodes, so Paperboat's own regions are not listed anywhere here.
 * A relay carries what can't go directly (it never sees inside the encryption); an edge is where your tunnels and
 * previews meet the internet (browser HTTPS ends there).
 */
export function NetworkPage({ tab }: { tab: "" | "addresses" | "services" }) {
  const workspace = useWorkspace()

  return (
    <div className="flex flex-col gap-8">
      <MachineTabs base="/network" tab={tab} tabs={networkTabs} />
      {tab === "" && (
        <>
          <RegionsSection workspace={workspace} />
          <RoutingSection workspace={workspace} />
        </>
      )}
      {tab === "addresses" && (
        <>
          <Addresses />
          <DomainList />
        </>
      )}
      {tab === "services" && <ServicesSection />}
    </div>
  )
}
