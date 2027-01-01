"use client"

import { useWorkspace } from "@/lib/api"
import { networkTabs } from "@/lib/sections"
import { DefaultDomains } from "@/components/network/default-domains"
import { WorkspaceDomains } from "@/components/domains/workspace-domains"
import { PageTabs } from "@/components/page-tabs"
import { RegionsSection } from "@/components/network/regions-section"
import { RoutingSection } from "@/components/network/routing-section"

/*
 * The Network page's tabs: Domains and Regions (your own). Users see regions, never Paperboat's nodes, so Paperboat's
 * own regions are not listed. A relay carries what can't go directly (it never sees inside the encryption); an edge is
 * where tunnels meet the internet (browser HTTPS ends there).
 */
export function NetworkPage({ tab }: { tab: (typeof networkTabs)[number]["slug"] }) {
  const workspace = useWorkspace()

  return (
    <div className="flex flex-col gap-6">
      <PageTabs
        label="Network"
        value={tab}
        tabs={networkTabs.map(({ slug, title }) => ({ id: slug, title, href: `/network/${slug}` }))}
      />
      {tab === "domains" && (
        <>
          <DefaultDomains />
          <WorkspaceDomains />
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
