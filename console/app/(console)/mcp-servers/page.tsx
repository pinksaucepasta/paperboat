import type { Metadata } from "next"
import { queryKeys } from "@/lib/query-keys"
import { sections } from "@/lib/sections"
import { UrlScope } from "@/components/list-toolbar"
import { McpServerList } from "@/components/mcp/mcp-list"
import { SectionPage } from "@/components/section-page"
import { WithSession } from "@/components/with-session"

export const metadata: Metadata = { title: sections.mcpServers.title }

type McpPage = { items: unknown[] | null; total: number }

// The first page of MCP servers (or the empty state), read on the server; shaped as mcpServersPageQuery's
// cursorPage returns it.
const reads = (workspace: string) => [
  {
    key: queryKeys.mcpServersPage(workspace, { workspace, q: "", page: 1 }),
    path: `mcp-servers?${new URLSearchParams({ workspace, limit: "50" })}`,
    select: (data: Record<string, unknown>) => {
      const page = data as unknown as McpPage
      return { items: page.items ?? [], total: page.total, page: 1 }
    },
  },
]

export default function Page() {
  return (
    <WithSession reads={reads}>
      <SectionPage id="mcpServers">
        <UrlScope>
          <McpServerList />
        </UrlScope>
      </SectionPage>
    </WithSession>
  )
}
