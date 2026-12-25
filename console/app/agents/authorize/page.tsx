import type { Metadata } from "next"
import { Suspense } from "react"
import { AgentAuthorize } from "@/components/agents/agent-authorize"

export const metadata: Metadata = { title: "Connect an agent" }

/** The server sends an AI agent's sign-in here (`?request=`), on a server with its own accounts. */
export default function AgentAuthorizePage() {
  return (
    <Suspense>
      <AgentAuthorize />
    </Suspense>
  )
}
