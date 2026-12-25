"use client"

import dynamic from "next/dynamic"
import { Overview } from "@/components/overview/overview"
import { Page, Tabbed } from "@/components/page"
import { Skeleton } from "@/components/ui/skeleton"
import { useCan, useFeature } from "@/lib/api"
import { orReload } from "@/lib/load-later"
import { useTab } from "@/lib/url-state"

const loadOpenProblems = () => import("@/components/problems/open-problems").then((m) => m.OpenProblems)
const OpenProblems = dynamic(orReload(loadOpenProblems), { loading: () => <Skeleton className="h-24 w-full" /> })
const loadStatusPage = () => import("@/components/problems/status-page").then((m) => m.StatusPage)
const StatusPage = dynamic(orReload(loadStatusPage), { loading: () => <Skeleton className="h-24 w-full" /> })

const ahead = { problems: loadOpenProblems, status: loadStatusPage }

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
        <Tabbed
          label="Overview"
          value={tab}
          onChange={setTab}
          ahead={ahead}
          tabs={tabs.map((id) => ({ id, title: titles[id] }))}
        >
          {shown}
        </Tabbed>
      ) : (
        shown
      )}
    </Page>
  )
}
