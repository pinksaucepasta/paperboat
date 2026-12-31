"use client"

import { CheckIcon, XIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useApiQuery } from "@/lib/api"
import { agentName, approveTeamAgent, removeTeamAgent, teamAgentsQuery, type TeamAgent } from "@/lib/mcp-agents"
import { listPageSize } from "@/lib/offset-page"
import { queryKeys } from "@/lib/query-keys"
import { usePageParam } from "@/lib/use-page-param"
import { needsApproval } from "@/components/access/api-tokens"
import { Table } from "@/components/data-table"
import { errorToast } from "@/components/error-reference"
import { ListPager } from "@/components/list-pager"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { SectionHeading } from "@/components/section"
import { Time } from "@/components/time"

/**
 * Access, AI agents of a team: its members' connected agents, for a member their own. An agent acts for its person in
 * every team of theirs.
 */
export function TeamAgents({ team }: { team: string }) {
  const queryClient = useQueryClient()
  const pages = usePageParam("", "team-page")
  const agents = useApiQuery(teamAgentsQuery(team, pages.page))
  const refresh = () => queryClient.invalidateQueries({ queryKey: queryKeys.teamAgents(team) })
  const approve = useMutation({
    mutationFn: (agent: TeamAgent) => approveTeamAgent(team, agent.id),
    onSuccess: refresh,
    onError: (error) => errorToast("Couldn’t approve the agent", error),
  })
  const name = (agent: TeamAgent) => agentName({ client_name: agent.name })
  const owner = (agent: TeamAgent) => (agent.mine ? "You" : agent.display_name || agent.email)
  if (agents.isError) return <LoadError what="AI agents" error={agents.error} retry={() => agents.refetch()} />
  // The person's own list above says it when nothing is connected.
  if (agents.data?.total === 0) return null
  return (
    <section className="flex flex-col gap-3">
      <SectionHeading title="In this team" />
      <Table
        lastLine
        items={agents.data?.items}
        rowKey={(agent) => agent.id}
        rowProps={(agent) => ({ "data-team-agent": agent.name })}
        placeholders={3}
        columns={[
          {
            header: "Agent",
            cellClassName: "py-2",
            bar: "w-28",
            second: "w-28 sm:hidden",
            cell: (agent) => (
              <>
                <span className="block truncate font-medium" title={name(agent)}>
                  {name(agent)}
                </span>
                {agent.needs_approval && (
                  <span className="block truncate text-xs text-warning">{needsApproval(agent.mine)}</span>
                )}
                <span className="block truncate text-xs text-muted-foreground sm:hidden">{owner(agent)}</span>
              </>
            ),
          },
          { header: "Owner", className: "hidden w-[35%] sm:table-cell", bar: "w-28", cell: owner },
          {
            header: "Last used",
            className: "hidden w-36 sm:table-cell xl:w-[15%]",
            bar: "w-20",
            cell: (agent) => <Time iso={agent.last_used_at} relative />,
          },
        ]}
        actions={(agent) => [
          ...(agent.needs_approval && agent.mine
            ? [{ key: "approve", label: "Approve", icon: CheckIcon, onSelect: () => approve.mutate(agent) }]
            : []),
          {
            key: "remove",
            label: "Remove from team",
            icon: XIcon,
            destructive: true,
            dialog: (control) => (
              <ConfirmAction
                {...control}
                title={`Remove ${name(agent)}?`}
                description="It loses access to this team at once, until its owner connects it again."
                action="Remove"
                pending="Removing…"
                mutation={{ mutationFn: () => removeTeamAgent(team, agent.id), onSuccess: refresh }}
              />
            ),
          },
        ]}
      />
      {agents.data && <ListPager page={agents.data.page} size={listPageSize} total={agents.data.total} go={pages.go} />}
    </section>
  )
}
