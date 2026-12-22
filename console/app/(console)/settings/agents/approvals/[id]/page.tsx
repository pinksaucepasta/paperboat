import type { Metadata } from "next"
import { Suspense } from "react"
import { McpApprovalPage } from "@/components/access/mcp-approval"
import { Crumb, CrumbLink, PageHeader } from "@/components/page-header"
import { sections } from "@/lib/sections"
import { WithSession } from "@/components/with-session"

export const metadata: Metadata = { title: "Approve an agent’s call" }

export default function Page({ params }: PageProps<"/settings/agents/approvals/[id]">) {
  return (
    <WithSession>
      <PageHeader>
        <CrumbLink href={sections.agents.href}>{sections.agents.title}</CrumbLink>
        <Crumb>Approval</Crumb>
      </PageHeader>
      <main className="mx-auto w-full max-w-6xl flex-1 px-4 py-6 md:px-8 md:py-8">
        <Suspense>
          <Approval params={params} />
        </Suspense>
      </main>
    </WithSession>
  )
}

async function Approval({ params }: Pick<PageProps<"/settings/agents/approvals/[id]">, "params">) {
  const { id } = await params
  return <McpApprovalPage id={id} />
}
