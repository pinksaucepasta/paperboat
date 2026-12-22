"use client"

import { useWorkspace } from "@/lib/api"
import { networkTabs } from "@/lib/sections"
import { DefaultDomains } from "@/components/network/default-domains"
import { DomainList } from "@/components/domains/domain-list"
import { PageTabs } from "@/components/page-tabs"
import { RegionsSection } from "@/components/network/regions-section"
import { RoutingSection } from "@/components/network/routing-section"
import { ServicesView } from "@/components/services/services-view"

/*
 * The Network page's tabs, like the machine page's (a route each): Services, Domains (the default
 * domains and your own) and Regions (your own regions, each opening to its edges and relays, and how your traffic uses
 * them). Users see regions, never Paperboat's nodes, so Paperboat's own regions are not listed anywhere here.
 * A relay carries what can't go directly (it never sees inside the encryption); an edge is where your tunnels and
 * previews meet the internet (browser HTTPS ends there).
 */
export function NetworkPage({ tab }: { tab: (typeof networkTabs)[number]["slug"] }) {
  const workspace = useWorkspace()

  return (
    <div className="flex flex-col gap-6">
      <PageTabs
        label="Network"
        value={tab}
        tabs={networkTabs.map(({ slug, title }) => ({ id: slug, title, href: slug ? `/network/${slug}` : "/network" }))}
      />
      {tab === "" && <ServicesView />}
      {tab === "domains" && (
        <>
          <DefaultDomains />
          <DomainList />
        </>
      )}
      {tab === "regions" && (
        <>
          <RegionsSection workspace={workspace} />
          <RoutingSection workspace={workspace} />
        </>
      )}
    </div>
  )
}
