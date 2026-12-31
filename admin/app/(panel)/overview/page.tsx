"use client"

import { Overview } from "@/components/overview/overview"
import { Page, Tabbed } from "@/components/page"
import { OpenProblems } from "@/components/problems/open-problems"
import { StatusPage } from "@/components/problems/status-page"
import { useCan, useFeature } from "@/lib/api"
import { useTab } from "@/lib/url-state"

const titles = { overview: "Overview", problems: "Problems", status: "Status page" }

export default function OverviewPage() {
  const operate = useCan("operate")
  const statusPage = useFeature("status_page")
  const tabs = [
    "overview" as const,
    ...(operate ? (["problems"] as const) : []),
    ...(operate && statusPage ? (["status"] as const) : []),
  ]
  const [tab, setTab] = useTab(tabs)
  const shown = { overview: <Overview />, problems: <OpenProblems />, status: <StatusPage /> }[tab]
  return (
    <Page title="Overview">
      {tabs.length > 1 ? (
        <Tabbed label="Overview" value={tab} onChange={setTab} tabs={tabs.map((id) => ({ id, title: titles[id] }))}>
          {shown}
        </Tabbed>
      ) : (
        shown
      )}
    </Page>
  )
}
