import type { Metadata } from "next"
import { queryKeys } from "@/lib/query-keys"
import { sections } from "@/lib/sections"
import { Agents } from "@/components/access/agents"
import { SectionPage } from "@/components/section-page"
import { WithSession } from "@/components/with-session"

export const metadata: Metadata = { title: sections.agents.title }

// Every connected agent (the server returns all active ones), read on the server so the list is in the first HTML.
const reads = () => [{ key: queryKeys.mcpClients, path: "mcp-clients" }]

export default function Page() {
  return (
    <WithSession reads={reads}>
      <SectionPage id="agents">
        <Agents />
      </SectionPage>
    </WithSession>
  )
}
