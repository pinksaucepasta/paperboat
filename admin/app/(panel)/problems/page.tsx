"use client"

import { Page, Tabbed } from "@/components/page"
import { OpenProblems } from "@/components/problems/open-problems"
import { StatusPage } from "@/components/problems/status-page"
import { useTab } from "@/lib/url-state"

export default function ProblemsPage() {
  const [tab, setTab] = useTab(["problems", "status"])
  return (
    <Page title="Problems">
      <Tabbed label="Problems" value={tab} onChange={setTab} tabs={[{ id: "problems", title: "Problems" }, { id: "status", title: "Status page" }]}>
        {tab === "problems" ? <OpenProblems /> : <StatusPage />}
      </Tabbed>
    </Page>
  )
}
