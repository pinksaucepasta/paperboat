import type { Metadata } from "next"
import { sections } from "@/lib/sections"
import { AccessPage } from "@/components/access/access-page"
import { UrlScope } from "@/components/list-toolbar"
import { SectionPage } from "@/components/section-page"
import { WithSession } from "@/components/with-session"
import { queryKeys } from "@/lib/query-keys"

export const metadata: Metadata = { title: sections.access.title }

const reads = (workspace: string) => [
  { key: queryKeys.policy(workspace), path: `workspaces/${encodeURIComponent(workspace)}/policy` },
]

export default function Page() {
  return (
    <WithSession reads={reads}>
      <SectionPage id="access">
        <UrlScope>
          <AccessPage />
        </UrlScope>
      </SectionPage>
    </WithSession>
  )
}
