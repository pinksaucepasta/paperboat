"use client"

import { WarningCircleIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useRouter } from "next/navigation"
import { useApiQuery, useMachines } from "@/lib/api"
import { mcpServerQuery, type McpServer } from "@/lib/mcp-servers"
import { connectCommand, mcpAccessLabel } from "@/lib/mcp-tools"
import { tunnelHealthQuery } from "@/lib/tunnels"
import { CommandBlock } from "@/components/add-machine-dialog"
import { CopyRow } from "@/components/copy-button"
import { ErrorMessage } from "@/components/error-reference"
import { Detail } from "@/components/machine-overview"
import { AllowedTools } from "@/components/mcp/allowed-tools"
import { useMcpActions } from "@/components/mcp/mcp-actions"
import { Crumb, CrumbLink, PageHeader } from "@/components/page-header"
import { DangerZone, SectionHeading } from "@/components/section"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { ShareWithTeam } from "@/components/tunnels/share-with-team"
import { TunnelTitle } from "@/components/tunnels/tunnel-rename"
import { TunnelStatus, tunnelState } from "@/components/tunnels/tunnel-status"

/** An MCP server's page: where it runs, who can use it, how agents connect, which tools they may call, deletion. */
export function McpServerPage({ id }: { id: string }) {
  const query = useApiQuery(mcpServerQuery(id))
  const server = query.data

  return (
    <>
      <PageHeader>
        <CrumbLink href="/mcp-servers">MCP servers</CrumbLink>
        {server ? <Crumb>{server.name}</Crumb> : <Skeleton className="my-0.5 h-4 w-24" />}
      </PageHeader>
      <main className="mx-auto flex w-full max-w-6xl flex-1 flex-col gap-10 px-4 py-6 md:px-8 md:py-8">
        {query.isError ? (
          <div className="flex flex-col items-center gap-4 py-24 text-center text-sm text-muted-foreground">
            <ErrorMessage error={query.error} />
            <Button variant="outline" size="sm" render={<Link href="/mcp-servers" />} nativeButton={false}>
              All MCP servers
            </Button>
          </div>
        ) : !server ? (
          <McpServerSkeleton />
        ) : (
          <Loaded server={server} />
        )}
      </main>
    </>
  )
}

const detailLabels = ["Machine", "Who can use it", "Created", "MCP server ID"]

/** The loaded page with placeholders for its values: fixed text stays real, each value gets its line height. */
function McpServerSkeleton() {
  return (
    <>
      <div className="flex min-w-0 flex-col gap-2">
        <Skeleton className="my-1 h-6 w-48" />
        <Skeleton className="my-0.5 h-4 w-24" />
      </div>
      <section className="flex flex-col gap-3">
        <SectionHeading title="Details" />
        <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
          {detailLabels.map((label) => (
            <Detail key={label} label={label}>
              <Skeleton className="h-4 w-32 max-w-full" />
            </Detail>
          ))}
        </dl>
      </section>
      <section className="flex flex-col gap-3">
        <SectionHeading title="Connect" />
        <div className="flex flex-col gap-6 border-t border-divider pt-3">
          <div className="flex flex-col gap-2">
            <p className="text-sm">Local agents</p>
            <Skeleton className="h-11 w-full rounded-lg" />
          </div>
          <div className="flex flex-col gap-2">
            <p className="text-sm">Cloud agents</p>
            <Skeleton className="h-8 w-full" />
          </div>
        </div>
      </section>
      <section className="flex flex-col gap-3">
        <SectionHeading title="Allowed tools" />
        <div className="border-t border-divider pt-3">
          <Skeleton className="h-8 w-full sm:w-80" />
        </div>
      </section>
    </>
  )
}

function Loaded({ server }: { server: McpServer }) {
  const router = useRouter()
  const { dialogs, openDelete } = useMcpActions(server, { onDeleted: () => router.push("/mcp-servers") })
  const machines = useMachines()
  const machine = machines.data?.find((entry) => entry.id === server.machine_id)

  return (
    <>
      <div className="flex min-w-0 flex-col gap-2">
        {server.can_manage ? (
          <TunnelTitle tunnel={server} />
        ) : (
          <h1 className="truncate font-heading text-2xl font-semibold tracking-tight">{server.name}</h1>
        )}
        <div className="text-sm text-muted-foreground">
          <TunnelStatus tunnel={server} />
        </div>
      </div>

      <HealthNotice server={server} />

      <section className="flex flex-col gap-3">
        <SectionHeading title="Details" />
        <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
          <Detail label="Machine">
            {machine ? (
              <Link href={`/machines/${machine.id}/mcp-servers`} className="underline-offset-4 hover:underline">
                {machine.alias}
              </Link>
            ) : undefined}
          </Detail>
          <Detail label="Who can use it">{mcpAccessLabel(server.access_mode)}</Detail>
          <Detail label="Created">
            <Time iso={server.created_at} />
          </Detail>
          <Detail label="MCP server ID" mono copy={server.id}>
            {server.id}
          </Detail>
        </dl>
      </section>

      <section className="flex flex-col gap-3">
        <SectionHeading title="Connect" />
        <div className="flex flex-col gap-6 border-t border-divider pt-3">
          <div className="flex flex-col gap-2">
            <p className="text-sm">Local agents</p>
            <CommandBlock command={connectCommand(server.name)} />
            <p className="text-xs text-muted-foreground">End-to-end encrypted.</p>
          </div>
          <div className="flex flex-col gap-2">
            <p className="text-sm">Cloud agents</p>
            <CopyRow value={server.url} className="-ml-2.5 font-mono text-code" />
            <p className="text-xs text-muted-foreground">
              Agents sign in with OAuth. Paperboat’s edge decrypts this address, like a browser preview.
            </p>
          </div>
        </div>
      </section>

      <AllowedTools server={server} />

      {server.can_manage && <ShareWithTeam kind="tunnel" id={server.id} />}

      {server.can_manage && (
        <DangerZone
          title="Delete MCP server"
          description="Agents can no longer reach it."
          action="Delete"
          onAction={openDelete}
        />
      )}
      {dialogs}
    </>
  )
}

/** When a running server isn't healthy, the server's own explanation and the fix it suggests. Paused is a choice, so it gets none. */
function HealthNotice({ server }: { server: McpServer }) {
  const problem = server.desired_state === "active" && !tunnelState(server).healthy
  const health = useApiQuery({ ...tunnelHealthQuery(server.id), enabled: problem })
  if (!problem || !health.data || health.data.overall_code === "ready") return null
  return (
    <div className="flex items-start gap-3 rounded-lg bg-surface p-4 text-sm">
      <WarningCircleIcon weight="fill" className="mt-0.5 size-4 shrink-0 text-destructive" />
      <div className="flex min-w-0 flex-col gap-0.5">
        <p className="font-medium">{health.data.summary}</p>
        {health.data.repair_action && <p className="text-muted-foreground">{health.data.repair_action}</p>}
      </div>
    </div>
  )
}
