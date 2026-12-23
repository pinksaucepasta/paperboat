"use client"

import { Capacity } from "@/components/infra/capacity"
import { ControlOperations, FailedMail } from "@/components/infra/runtime"
import { Traffic } from "@/components/infra/traffic"
import { Page } from "@/components/page"
import { Tabbed } from "@/components/page-tabs"
import { useTab } from "@/lib/url-state"

export default function HealthPage() {
  const [view, setView] = useTab(["capacity", "traffic", "queues"])
  return (
    <Page title="Health">
      <Tabbed label="Health" value={view} onChange={setView} tabs={[["capacity", "Capacity"], ["traffic", "Traffic"], ["queues", "Queues"]]}>
        {view === "capacity" && <Capacity />}
        {view === "traffic" && <Traffic />}
        {view === "queues" && (
          <>
            <ControlOperations />
            <FailedMail />
          </>
        )}
      </Tabbed>
    </Page>
  )
}
