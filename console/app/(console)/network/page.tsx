import type { Metadata } from "next"
import { queryKeys } from "@/lib/query-keys"
import { sections } from "@/lib/sections"
import { UrlScope } from "@/components/list-toolbar"
import { SectionPage } from "@/components/section-page"
import { NetworkPage } from "@/components/network/network-page"
import { WithSession } from "@/components/with-session"

export const metadata: Metadata = { title: sections.network.title }

const reads = (workspace: string) => [
  {
    key: queryKeys.services(workspace, undefined, "", 1),
    path: `services?${new URLSearchParams({ workspace, limit: "50" })}`,
    select: ({ items, total }: Record<string, unknown>) => ({ items, total, page: 1 }),
  },
]

export default function Page() {
  return (
    <WithSession reads={reads}>
      <SectionPage id="network">
        <UrlScope>
          <NetworkPage tab="" />
        </UrlScope>
      </SectionPage>
    </WithSession>
  )
}
