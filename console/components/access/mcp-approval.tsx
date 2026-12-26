"use client"

import { CheckCircleIcon, ClockIcon, XCircleIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { ApiError, useApiQuery } from "@/lib/api"
import {
  agentWithHost,
  duplicateAgentIds,
  mcpClientsQuery,
  approvalStateText,
  argumentRows,
  decideMcpApproval,
  mcpApprovalQuery,
  toolTitle,
  type McpApproval,
} from "@/lib/mcp-agents"
import { queryKeys } from "@/lib/query-keys"
import { sections } from "@/lib/sections"
import { useNow } from "@/lib/use-now"
import { ErrorMessage } from "@/components/error-reference"
import { LoadError } from "@/components/load-error"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"

/**
 * The page a risky hosted call sends you to: what the agent wants to run, with its exact arguments, and one
 * decision. Approving lets that one call run once; it is not a standing permission.
 */
export function McpApprovalPage({ id }: { id: string }) {
  const query = useApiQuery(mcpApprovalQuery(id))
  const clients = useApiQuery(mcpClientsQuery)
  const queryClient = useQueryClient()
  const now = useNow(10_000)
  const decide = useMutation({
    mutationFn: (decision: "approve" | "deny") => decideMcpApproval(id, decision),
    onSuccess: (data) => queryClient.setQueryData(queryKeys.mcpApproval(id), data),
    // 409: someone decided it, or it expired, in the meantime; show what it is now.
    onError: () => queryClient.invalidateQueries({ queryKey: queryKeys.mcpApproval(id) }),
  })
  if (query.isError) {
    if (query.error instanceof ApiError && query.error.status === 404) {
      return (
        <Panel title="Approval not found">
          <p className="text-sm text-muted-foreground">
            This link doesn’t match an approval on your account. Ask the agent to try again for a new one.
          </p>
          <BackLink />
        </Panel>
      )
    }
    return <LoadError what="this approval" error={query.error} retry={() => query.refetch()} />
  }
  if (!query.data) {
    return (
      <Panel title="Approve this call?">
        <Skeleton className="my-0.5 h-4 w-72 max-w-full" />
        <Skeleton className="h-40 rounded-lg" />
      </Panel>
    )
  }
  const approval = query.data.approval
  const state =
    approval.state === "pending" && now > 0 && Date.parse(approval.expires_at) < now ? "expired" : approval.state
  // The approval carries the client id only; the name the agent gave is on its connection.
  const allClients = clients.data?.clients ?? []
  const matched = allClients.find((client) => client.id === approval.mcp_client_id)
  const agent = agentWithHost(matched ?? approval, matched ? duplicateAgentIds(allClients).has(matched.id) : false)
  const title = toolTitle(approval.tool)
  return (
    <Panel
      title={title}
      subtitle={
        <>
          {agent} asked to run <code className="font-mono text-code">{approval.tool}</code>.
        </>
      }
      state={state}
    >
      {approval.question && <p className="text-base">{approval.question}</p>}
      <Details approval={approval} agent={agent} state={state} />
      {state === "pending" ? (
        <div className="flex flex-col gap-3">
          <div className="flex flex-col gap-2 sm:flex-row">
            <Button size="lg" variant="outline" disabled={decide.isPending} onClick={() => decide.mutate("deny")}>
              Deny
            </Button>
            <Button size="lg" disabled={decide.isPending} onClick={() => decide.mutate("approve")}>
              Approve once
            </Button>
          </div>
          <p className="text-sm text-muted-foreground">
            Approving lets {agent} run this one call, once. Anything else it asks for needs its own approval.
          </p>
          {decide.isError && (
            <p className="text-sm text-destructive">
              <ErrorMessage error={decide.error} />
            </p>
          )}
        </div>
      ) : (
        <Result state={state} />
      )}
    </Panel>
  )
}

function Panel({
  title,
  subtitle,
  state,
  children,
}: {
  title: string
  subtitle?: React.ReactNode
  state?: McpApproval["state"]
  children: React.ReactNode
}) {
  return (
    <div className="flex flex-col gap-5" data-approval-state={state}>
      <div className="flex flex-col gap-1">
        <h1 className="text-xl font-semibold tracking-tight">{title}</h1>
        {subtitle && <p className="text-sm text-muted-foreground">{subtitle}</p>}
      </div>
      {children}
    </div>
  )
}

function Details({ approval, agent, state }: { approval: McpApproval; agent: string; state: McpApproval["state"] }) {
  const rows = argumentRows(approval.arguments)
  return (
    <dl className="flex flex-col surface rounded-lg px-4 text-sm">
      <Row label="Agent">
        <span title={approval.client_id}>{agent}</span>
        {!agent.includes(approval.client_id) && (
          <span className="block font-mono text-code [overflow-wrap:anywhere] text-muted-foreground">
            {approval.client_id}
          </span>
        )}
      </Row>
      <Row label="Details">
        {rows.length === 0 ? (
          <span className="text-muted-foreground">None</span>
        ) : (
          <ul className="flex flex-col gap-2">
            {rows.map((row) => (
              <li key={row.key} className="min-w-0">
                <span className="block text-xs text-muted-foreground">{row.key}</span>
                <span className="block font-mono text-code [overflow-wrap:anywhere] break-words whitespace-pre-wrap">
                  {row.value}
                </span>
              </li>
            ))}
          </ul>
        )}
      </Row>
      {(state === "pending" || state === "approved" || state === "expired") && (
        <Row label={state === "expired" ? "Expired" : "Expires"}>
          <Time iso={approval.expires_at} relative />
          {state === "approved" && (
            <span className="block text-muted-foreground">The agent must repeat the call before then.</span>
          )}
        </Row>
      )}
    </dl>
  )
}

function Row({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="grid gap-1 border-b border-divider py-3 last:border-b-0 sm:grid-cols-[7rem_minmax(0,1fr)] sm:gap-4">
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="min-w-0">{children}</dd>
    </div>
  )
}

function Result({ state }: { state: McpApproval["state"] }) {
  const Icon = state === "approved" || state === "used" ? CheckCircleIcon : state === "denied" ? XCircleIcon : ClockIcon
  return (
    <div className="flex flex-col gap-3">
      <p className="flex items-start gap-2 text-sm" role="status">
        <Icon className="mt-0.5 size-5 shrink-0 text-muted-foreground" />
        {approvalStateText(state)}
      </p>
      <BackLink />
    </div>
  )
}

function BackLink() {
  return (
    <Button variant="outline" className="self-start" nativeButton={false} render={<Link href={sections.agents.href} />}>
      Back to AI agents
    </Button>
  )
}
