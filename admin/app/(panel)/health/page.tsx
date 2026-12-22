"use client"

import { Capacity } from "@/components/infra/capacity"
import { HostHealth } from "@/components/infra/host-health"
import { ControlOperations, FailedMail } from "@/components/infra/runtime"
import { Traffic } from "@/components/infra/traffic"
import { Page } from "@/components/page"
import { Tabbed } from "@/components/page-tabs"
import { useTab } from "@/lib/url-state"

export default function HealthPage() {
  const [view, setView] = useTab(["alerts", "capacity", "traffic", "queues"])
  return (
    <Page title="Health">
      <Tabbed label="Health" value={view} onChange={setView} tabs={[["alerts", "Hosts & canary"], ["capacity", "Capacity"], ["traffic", "Traffic"], ["queues", "Queues"]]}>
        {view === "alerts" && <HostHealth />}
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
