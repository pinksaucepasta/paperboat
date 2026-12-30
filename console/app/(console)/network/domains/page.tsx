import type { Metadata } from "next"
import { Suspense } from "react"
import { wholeList } from "@/lib/offset-page"
import { queryKeys } from "@/lib/query-keys"
import { sections } from "@/lib/sections"
import { SectionPage } from "@/components/section-page"
import { NetworkPage } from "@/components/network/network-page"
import { WithSession } from "@/components/with-session"
import { WorkspaceFromLink } from "@/components/usage/workspace-from-link"

export const metadata: Metadata = { title: sections.network.title }

const reads = (workspace: string) => [
  {
    key: queryKeys.workspaceDomains(workspace),
    path: `domains?${new URLSearchParams({ workspace, limit: "200" })}`,
    select: wholeList,
  },
]

export default function Page() {
  return (
    <WithSession reads={reads}>
      <SectionPage id="network">
        {/* ?workspace= in the certificate mail's link; it draws nothing. */}
        <Suspense>
          <WorkspaceFromLink />
        </Suspense>
        <NetworkPage tab="domains" />
      </SectionPage>
    </WithSession>
  )
}
