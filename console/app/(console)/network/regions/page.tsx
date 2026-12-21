import type { Metadata } from "next"
import { queryKeys } from "@/lib/query-keys"
import { sections } from "@/lib/sections"
import { SectionPage } from "@/components/section-page"
import { NetworkPage } from "@/components/network/network-page"
import { WithSession } from "@/components/with-session"

export const metadata: Metadata = { title: sections.network.title }

const reads = (workspace: string) => {
  const team = workspace !== "personal"
  const scope = new URLSearchParams(team ? { scope_kind: "team", scope_id: workspace } : { scope_kind: "account" })
  return [
    { key: queryKeys.regions(team ? `team:${workspace}` : "account:"), path: `selfhost/regions?${scope}` },
  ]
}

export default function Page() {
  return (
    <WithSession reads={reads}>
      <SectionPage id="network">
        <NetworkPage tab="regions" />
      </SectionPage>
    </WithSession>
  )
}
