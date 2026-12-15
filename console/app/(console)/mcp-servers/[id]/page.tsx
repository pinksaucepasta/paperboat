import type { Metadata } from "next"
import { Suspense } from "react"
import { McpServerPage } from "@/components/mcp/mcp-page"

export const metadata: Metadata = { title: "MCP server" }

export default function Page({ params }: PageProps<"/mcp-servers/[id]">) {
  return (
    <Suspense>
      <McpServer params={params} />
    </Suspense>
  )
}

async function McpServer({ params }: Pick<PageProps<"/mcp-servers/[id]">, "params">) {
  const { id } = await params
  return <McpServerPage id={id} />
}
