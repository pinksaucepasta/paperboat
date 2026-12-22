"use client"

import { FleetOffline, FleetRollouts, FleetVersions } from "@/components/fleet"
import { Page } from "@/components/page"
import { ClientFloor, ReleaseAuthority } from "@/components/releases"
import { Tabbed } from "@/components/page-tabs"
import { useOperator } from "@/lib/api"
import { fleetTabs } from "@/lib/sections"
import { useTab } from "@/lib/url-state"

export default function FleetPage() {
  const tabs = fleetTabs(useOperator()?.role)
  const [view, setView] = useTab(tabs.map(([v]) => v))
  return (
    <Page title="Fleet">
      <Tabbed label="Fleet" value={view} onChange={setView} tabs={tabs}>
        {view === "versions" && <FleetVersions />}
        {view === "rollouts" && <FleetRollouts />}
        {view === "offline" && <FleetOffline />}
        {view === "floor" && (
          <div className="flex flex-col gap-8">
            <ClientFloor />
            <ClientFloor component="edge" />
            <ClientFloor component="relay" />
          </div>
        )}
        {view === "authority" && <ReleaseAuthority />}
      </Tabbed>
    </Page>
  )
}
