"use client"

import { Blocked } from "@/components/abuse/blocked"
import { Reports } from "@/components/abuse/reports"
import { Page, Tabbed } from "@/components/page"
import { useApiQuery, useFeature, type Data } from "@/lib/api"
import { useTab } from "@/lib/url-state"

export default function AbusePage() {
  return useFeature("own_accounts") ? (
    <Page title="Blocked addresses">
      <Blocked />
    </Page>
  ) : (
    <Abuse />
  )
}

function Abuse() {
  const [tab, setTab] = useTab(["reports", "blocked"])
  const open = useApiQuery<Data<"/v1/admin/abuse-reports">>(
    ["open-reports"],
    "/v1/admin/abuse-reports?status=open&limit=1",
    60_000,
  )
  return (
    <Page title="Abuse">
      <Tabbed
        label="Abuse"
        value={tab}
        onChange={setTab}
        tabs={[
          { id: "reports", title: "Reports", count: open.data?.total ?? (open.isError ? null : undefined) },
          { id: "blocked", title: "Blocked" },
        ]}
      >
        {tab === "reports" ? <Reports /> : <Blocked />}
      </Tabbed>
    </Page>
  )
}
