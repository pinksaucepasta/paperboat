"use client"

import { CheckCircleIcon, CircleNotchIcon, XCircleIcon } from "@phosphor-icons/react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { useSearchParams } from "next/navigation"
import { BrandScreen, Heading, Outcome, brandPrimary, brandSecondary } from "@/components/brand-screen"
import { ErrorMessage } from "@/components/error-reference"
import { Button } from "@/components/button"
import { api, ApiError, type Data } from "@/lib/api"
import { isLoopbackRedirect } from "@/lib/mcp-agents"

type AgentRequest = Data<"/v1/auth/agent-requests/{request_id}">
type Answer = Data<"/v1/auth/agent-requests/{request_id}/approve", "post">

/** Schemes that run or show something in this page instead of handing the answer to the agent. */
const unsafeSchemes = ["javascript:", "data:", "vbscript:", "file:", "blob:"]

/** `/agents/authorize?request=…`: an AI agent asks to use your account; you allow or deny it once. */
export function AgentAuthorize() {
  const id = useSearchParams().get("request") ?? ""
  return (
    <BrandScreen>{id ? <Request path={`auth/agent-requests/${encodeURIComponent(id)}`} /> : <Closed />}</BrandScreen>
  )
}

function Request({ path }: { path: string }) {
  const request = useQuery({
    queryKey: ["agent-request", path],
    queryFn: ({ signal }) => api<AgentRequest>(path, { signal }),
    retry: false,
    // It is answered once: asking again afterwards would only say that it is closed.
    staleTime: Infinity,
  })
  const answer = useMutation({
    mutationFn: async (decision: "approve" | "deny") => {
      const { url } = await api<Answer>(`${path}/${decision}`, { method: "POST" })
      if (unsafeSchemes.includes(new URL(url).protocol))
        throw new ApiError(502, "invalid_response", "The agent’s address cannot be opened.")
      window.location.assign(url)
      return decision
    },
  })

  if (answer.isSuccess) {
    const allowed = answer.data === "approve"
    const Icon = allowed ? CheckCircleIcon : XCircleIcon
    return (
      <Outcome icon={<Icon className="size-8 text-white" />} title={allowed ? "Agent connected" : "Agent refused"}>
        You can close this tab.
      </Outcome>
    )
  }
  if (request.isError) {
    if (request.error instanceof ApiError && request.error.code === "agent_request_closed") return <Closed />
    return (
      <Outcome icon={<XCircleIcon className="size-8 text-white" />} title="This request did not load">
        <ErrorMessage error={request.error} />
      </Outcome>
    )
  }
  if (request.isPending) return <CircleNotchIcon className="mx-auto size-5 animate-spin text-white/75" />

  return (
    <div className="flex flex-col gap-5">
      <Heading
        title="Connect this AI agent?"
        text={
          <>
            <span className="font-medium break-words text-white">{request.data.client_name}</span> wants to use your
            Paperboat account. The name is its own and is not checked.
          </>
        }
      />
      {isLoopbackRedirect(request.data.redirect_address) ? (
        <p className="text-sm text-white/85">After this you go back to the agent on this computer.</p>
      ) : (
        <div>
          <p className="text-sm text-white/85">The answer goes to</p>
          <p className="font-mono break-all">{request.data.redirect_address}</p>
        </div>
      )}
      {answer.error && (
        <p role="alert" className="text-sm text-white">
          <ErrorMessage error={answer.error} />
        </p>
      )}
      <div className="flex gap-2">
        <Button
          size="lg"
          variant="outline"
          className={`flex-1 ${brandSecondary}`}
          disabled={answer.isPending}
          onClick={() => answer.mutate("deny")}
        >
          Deny
        </Button>
        <Button
          size="lg"
          className={`flex-1 ${brandPrimary}`}
          disabled={answer.isPending}
          onClick={() => answer.mutate("approve")}
        >
          Allow
        </Button>
      </div>
    </div>
  )
}

function Closed() {
  return (
    <Outcome icon={<XCircleIcon className="size-8 text-white" />} title="This request is closed">
      Start again in the agent.
    </Outcome>
  )
}
