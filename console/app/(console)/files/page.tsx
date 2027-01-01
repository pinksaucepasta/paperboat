import type { Metadata } from "next"
import { wholeList } from "@/lib/offset-page"
import { queryKeys } from "@/lib/query-keys"
import { sections } from "@/lib/sections"
import { UrlScope } from "@/components/list-toolbar"
import { SectionPage } from "@/components/section-page"
import { FileList } from "@/components/files/file-list"
import { WithSession } from "@/components/with-session"
import { readGeneration, readMachine, readMachines, type PageReads } from "@/lib/server/prefetch"

export const metadata: Metadata = { title: sections.files.title }

// Requests and transfers sit above the Inbox; read on the server, they don't push it down on load.
const reads: PageReads = (workspace, search) => [
  {
    key: [...queryKeys.inboxRequests(workspace), "for-me"],
    path: `team-inbox/requests?${new URLSearchParams({ workspace, state: "pending", owner: "mine", limit: "200" })}`,
    select: wholeList,
  },
  {
    key: [...queryKeys.inboxRequests(workspace), "transfers"],
    path: `team-inbox/requests?${new URLSearchParams({ workspace, state: "transfer", limit: "200" })}`,
    select: wholeList,
  },
  readMachines(workspace),
  readGeneration,
  ...(search.get("machine") ? [readMachine(search.get("machine")!)] : []),
]

export default function Page() {
  return (
    <WithSession reads={reads}>
      <SectionPage id="files">
        <UrlScope>
          <FileList />
        </UrlScope>
      </SectionPage>
    </WithSession>
  )
}
