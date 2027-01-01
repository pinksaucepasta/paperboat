"use client"

import { CheckCircleIcon, CircleNotchIcon, XCircleIcon } from "@phosphor-icons/react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { useSearchParams } from "next/navigation"
import { useState } from "react"
import { AccountCard } from "@/components/accounts/parts"
import { AgentPermissions } from "@/components/agents/agent-permissions"
import { BrandScreen, Outcome } from "@/components/brand-screen"
import { ErrorMessage } from "@/components/error-reference"
import { Button } from "@/components/button"
import { api, ApiError, type Data } from "@/lib/api"
import { appName, webHost, writeToolsets } from "@/lib/mcp-agents"

type AgentRequest = Data<"/v1/auth/agent-requests/{request_id}">
type Answer = Data<"/v1/auth/agent-requests/{request_id}/approve", "post">

/** Schemes that run or show something in this page instead of handing the answer to the agent. */
const unsafeSchemes = ["javascript:", "data:", "vbscript:", "file:", "blob:"]

/** `/agents/authorize?request=…`: an AI agent asks to use your account; you connect it with what it may do, or cancel. */
export function AgentAuthorize() {
  const id = useSearchParams().get("request") ?? ""
  return id ? <Request path={`auth/agent-requests/${encodeURIComponent(id)}`} /> : <Closed />
}

function Request({ path }: { path: string }) {
  const request = useQuery({
    queryKey: ["agent-request", path],
    queryFn: ({ signal }) => api<AgentRequest>(path, { signal }),
    retry: false,
    // It is answered once: asking again afterwards would only say that it is closed.
    staleTime: Infinity,
  })
  // Everything is allowed until the person unticks it.
  const [held, setHeld] = useState<string[]>(() => writeToolsets.map((set) => set.id))
  const answer = useMutation({
    mutationFn: async (decision: "approve" | "deny") => {
      const { url } = await api<Answer>(`${path}/${decision}`, {
        method: "POST",
        ...(decision === "approve" && {
          headers: { "content-type": "application/json" },
          body: JSON.stringify({ write_toolsets: held }),
        }),
      })
      if (unsafeSchemes.includes(new URL(url).protocol))
        throw new ApiError(502, "invalid_response", "The agent’s address cannot be opened.")
      window.location.assign(url)
      return decision
    },
  })

  if (answer.isSuccess) {
    const connected = answer.data === "approve"
    const Icon = connected ? CheckCircleIcon : XCircleIcon
    return (
      <BrandScreen>
        <Outcome icon={<Icon className="size-8 text-white" />} title={connected ? "Connected" : "Not connected"}>
          You can close this tab.
        </Outcome>
      </BrandScreen>
    )
  }
  if (request.isError) {
    if (request.error instanceof ApiError && request.error.code === "agent_request_closed") return <Closed />
    return (
      <BrandScreen>
        <Outcome icon={<XCircleIcon className="size-8 text-white" />} title="This request did not load">
          <ErrorMessage error={request.error} />
        </Outcome>
      </BrandScreen>
    )
  }
  if (request.isPending)
    return (
      <BrandScreen>
        <CircleNotchIcon className="mx-auto size-5 animate-spin text-white/75" />
      </BrandScreen>
    )

  const site = webHost(request.data.redirect_address)
  return (
    <AccountCard title={`Connect ${appName(request.data.client_name)}?`}>
      <p className="text-sm text-muted-foreground">
        It can see your machines, tunnels and teams, and do what you tick.
      </p>
      <AgentPermissions held={held} onChange={setHeld} disabled={answer.isPending} />
      {answer.error && (
        <p role="alert" className="text-sm text-destructive">
          <ErrorMessage error={answer.error} />
        </p>
      )}
      <div className="grid grid-cols-2 gap-2">
        <Button size="lg" variant="outline" disabled={answer.isPending} onClick={() => answer.mutate("deny")}>
          Cancel
        </Button>
        <Button size="lg" disabled={answer.isPending} onClick={() => answer.mutate("approve")}>
          Connect
        </Button>
      </div>
      {site && (
        <p className="truncate text-center text-xs text-muted-foreground" title={site}>
          Returns to {site}
        </p>
      )}
    </AccountCard>
  )
}

function Closed() {
  return (
    <BrandScreen>
      <Outcome icon={<XCircleIcon className="size-8 text-white" />} title="This request is closed">
        Start again in the agent.
      </Outcome>
    </BrandScreen>
  )
}
