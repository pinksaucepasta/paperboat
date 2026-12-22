"use client"

import { AbuseReports } from "@/components/abuse-reports"
import { Publications } from "@/components/infra/runtime"
import { IPBlockList } from "@/components/ip-blocks"
import { Page } from "@/components/page"
import { Tabbed } from "@/components/page-tabs"
import { useOperator } from "@/lib/api"
import { abuseTabs } from "@/lib/sections"
import { useTab } from "@/lib/url-state"

/** Everything that stops abuse: the reports queue, hostname takedowns and network blocks. */
export default function AbusePage() {
  const tabs = abuseTabs(useOperator()?.role)
  const [view, setView] = useTab(tabs.map(([v]) => v))
  return (
    <Page title="Abuse">
      <Tabbed label="Abuse" value={view} onChange={setView} tabs={tabs}>
        {view === "reports" && <AbuseReports />}
        {view === "hostnames" && <Publications />}
        {view === "networks" && <IPBlockList />}
      </Tabbed>
    </Page>
  )
}
