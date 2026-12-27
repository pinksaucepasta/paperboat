import type { Metadata } from "next"
import { asPage, pagePath } from "@/lib/offset-page"
import { queryKeys } from "@/lib/query-keys"
import { sections } from "@/lib/sections"
import { Agents } from "@/components/access/agents"
import { SectionPage } from "@/components/section-page"
import { WithSession } from "@/components/with-session"

export const metadata: Metadata = { title: sections.agents.title }

// The first page of connected agents, read on the server so the list is in the first HTML.
const reads = () => [{ key: [...queryKeys.mcpClients, 1], path: pagePath("mcp-clients"), select: asPage }]

export default function Page() {
  return (
    <WithSession reads={reads}>
      <SectionPage id="agents">
        <Agents />
      </SectionPage>
    </WithSession>
  )
}
