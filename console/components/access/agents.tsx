"use client"

import { ListPager } from "@/components/list-pager"
import { listPageSize } from "@/lib/offset-page"
import { usePageParam } from "@/lib/use-page-param"
import { CheckIcon, PlusIcon, RobotIcon, SlidersHorizontalIcon, XIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { useApiQuery } from "@/lib/api"
import {
  accessText,
  agentName,
  approveMcpClient,
  disconnectMcpClient,
  mcpClientsQuery,
  setMcpClientToolsets,
  writeToolsets,
  type McpClient,
} from "@/lib/mcp-agents"
import { useCount } from "@/lib/last-count"
import { queryKeys } from "@/lib/query-keys"
import { needsApproval } from "@/components/access/api-tokens"
import { ConnectAgent } from "@/components/access/agent-connect"
import { AgentPermissions } from "@/components/agents/agent-permissions"
import { Button } from "@/components/button"
import { Name, Table } from "@/components/data-table"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { ConfirmAction, ListToolbar } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { TextSkeleton } from "@/components/skeletons"
import { Time } from "@/components/time"
import { ListOrEmpty } from "@/components/list-or-empty"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"

/** Settings → AI agents: the agents connected to your account, what each may change, and how to connect another. */
export function Agents() {
  const queryClient = useQueryClient()
  const pages = usePageParam("")
  const clients = useApiQuery(mcpClientsQuery(pages.page))
  const [connecting, setConnecting] = useState(false)
  const [editing, setEditing] = useState<McpClient>()
  const agents = clients.data?.items
  // Which rows have the line that says so, a bit each.
  const approvals = useCount(
    "approvals",
    agents?.slice(0, 30).reduce((sum, agent, row) => sum + (agent.needs_approval ? 1 << row : 0), 0),
  )
  const approve = useMutation({
    mutationFn: (agent: McpClient) => approveMcpClient(agent.id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: queryKeys.mcpClients }),
    onError: (error) => errorToast("Couldn’t approve the agent", error),
  })
  const connect = (
    <Button size="lg" onClick={() => setConnecting(true)}>
      <PlusIcon data-icon="inline-start" />
      Connect agent
    </Button>
  )
  const lastUsed = (agent: McpClient) =>
    agent.last_used_at ? <Time iso={agent.last_used_at} relative /> : "Never used"
  return (
    <>
      {clients.isError ? (
        <LoadError what="your agents" error={clients.error} retry={() => clients.refetch()} />
      ) : (
        <ListOrEmpty
          isEmpty={agents && agents.length === 0}
          empty={
            <Empty className="py-16">
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  <RobotIcon />
                </EmptyMedia>
                <EmptyTitle>No agents connected</EmptyTitle>
                <EmptyDescription>An agent sees your account and changes only what you allow.</EmptyDescription>
              </EmptyHeader>
              <EmptyContent>{connect}</EmptyContent>
            </Empty>
          }
        >
          <div className="flex flex-col gap-3">
            <ListToolbar>{connect}</ListToolbar>
            <Table
              lastLine
              items={agents}
              rowKey={(agent) => agent.id}
              rowProps={(agent) => ({ "data-agent": agent.id })}
              placeholders={3}
              columns={[
                {
                  header: "Agent",
                  cellClassName: "py-2",
                  loading: (row) => (
                    <>
                      <TextSkeleton line="h-5" className="w-28" />
                      {row < 30 && (approvals & (1 << row)) !== 0 && <TextSkeleton line="text-xs" className="w-36" />}
                      <TextSkeleton line="text-xs sm:hidden" className="w-40" />
                      <TextSkeleton line="text-xs sm:hidden" className="w-20" />
                    </>
                  ),
                  cell: (agent) => (
                    <>
                      <Name title={agentName(agent)} onOpen={() => setEditing(agent)} />
                      {agent.needs_approval && (
                        <span className="block truncate text-xs text-warning">{needsApproval(true)}</span>
                      )}
                      {/* On a phone the other columns are under the name. */}
                      <span className="block truncate text-xs text-muted-foreground sm:hidden">
                        {accessText(agent)}
                      </span>
                      <span className="block text-xs text-muted-foreground sm:hidden">{lastUsed(agent)}</span>
                    </>
                  ),
                },
                {
                  header: "Permissions",
                  className: "hidden w-[45%] sm:table-cell",
                  bar: "w-40",
                  cell: accessText,
                },
                { header: "Last used", className: "hidden w-36 sm:table-cell xl:w-[15%]", bar: "w-20", cell: lastUsed },
              ]}
              actions={(agent) => [
                ...(agent.needs_approval
                  ? [{ key: "approve", label: "Approve", icon: CheckIcon, onSelect: () => approve.mutate(agent) }]
                  : []),
                {
                  key: "permissions",
                  label: "Permissions",
                  icon: SlidersHorizontalIcon,
                  onSelect: () => setEditing(agent),
                },
                {
                  key: "disconnect",
                  label: "Disconnect",
                  icon: XIcon,
                  destructive: true,
                  dialog: (control) => (
                    <ConfirmAction
                      {...control}
                      title={`Disconnect ${agentName(agent)}?`}
                      description="It loses access right away."
                      action="Disconnect"
                      pending="Disconnecting…"
                      mutation={{
                        mutationFn: () => disconnectMcpClient(agent.id),
                        onSuccess: () => queryClient.invalidateQueries({ queryKey: queryKeys.mcpClients }),
                      }}
                    />
                  ),
                },
              ]}
            />
            {clients.data && (
              <ListPager page={clients.data.page} size={listPageSize} total={clients.data.total} go={pages.go} />
            )}
          </div>
        </ListOrEmpty>
      )}
      {connecting && (
        <ConnectAgent
          onClose={() => setConnecting(false)}
          onPermissions={(agent) => {
            setConnecting(false)
            setEditing(agent)
          }}
        />
      )}
      {editing && <Permissions agent={editing} onClose={() => setEditing(undefined)} />}
    </>
  )
}

function Permissions({ agent, onClose }: { agent: McpClient; onClose: () => void }) {
  const queryClient = useQueryClient()
  const [held, setHeld] = useState<string[]>(
    writeToolsets.map((set) => set.id).filter((id) => agent.write_toolsets.includes(id)),
  )
  const save = useMutation({
    mutationFn: () => setMcpClientToolsets(agent.id, held),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: queryKeys.mcpClients })
      onClose()
    },
  })
  return (
    <Dialog open onOpenChange={(open) => !open && !save.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{agentName(agent)}</DialogTitle>
        </DialogHeader>
        <AgentPermissions held={held} onChange={setHeld} disabled={save.isPending} />
        {save.isError && (
          <p className="text-sm text-destructive">
            <ErrorMessage error={save.error} />
          </p>
        )}
        <DialogFooter>
          <Button variant="outline" size="lg" onClick={onClose} disabled={save.isPending}>
            Cancel
          </Button>
          <Button size="lg" onClick={() => save.mutate()} disabled={save.isPending}>
            {save.isPending ? "Saving…" : "Save"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
