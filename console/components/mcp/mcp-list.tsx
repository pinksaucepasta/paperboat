"use client"

import { RobotIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useDeferredValue } from "react"
import { useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { cursorPageSize } from "@/lib/cursor-pages"
import { mcpServersPageQuery, type McpServer } from "@/lib/mcp-servers"
import { mcpAccessLabel, toolsLabel } from "@/lib/mcp-tools"
import { usePageParam } from "@/lib/use-page-param"
import { useLastCount } from "@/lib/last-count"
import { useWorkspaceId } from "@/lib/workspace"
import { ListPager } from "@/components/list-pager"
import { NewMcpServerButton } from "@/components/mcp/new-mcp-server"
import { useMcpActions } from "@/components/mcp/mcp-actions"
import { RememberedEmpty } from "@/components/remembered-empty"
import { TunnelStatus } from "@/components/tunnels/tunnel-status"
import { SearchField, useListScope } from "@/components/list-toolbar"
import { useCurrentMachine } from "@/components/machine-shell"
import { RowMenus } from "@/components/row-menus"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { LoadError } from "@/components/load-error"
import { TableRowsSkeleton } from "@/components/skeletons"
import { useShellState } from "@/lib/use-shell-state"

/** The machine page's MCP servers tab. */
export function MachineMcpServers() {
  return <McpServerList machine={useCurrentMachine()} />
}

/** MCP servers published from machines: each is a tunnel that agents use through Paperboat. */
export function McpServerList({ machine: tabMachine }: { machine?: Machine }) {
  const workspace = useWorkspace()
  const { scope, machine, aliasOf } = useListScope(tabMachine)
  const [search, setSearch] = useShellState("mcp/mcp-list.tsx:search", "")
  const q = useDeferredValue(search.trim())
  const pages = usePageParam(`${q}|${scope ?? ""}`)
  const query = useApiQuery({
    ...mcpServersPageQuery({ workspace: workspace?.id ?? "", q, page: pages.page, machine: scope ?? undefined }),
    enabled: Boolean(workspace),
  })
  const shown = query.data?.items ?? []
  // The cookie's workspace: known in the browser before the session is (the prerendered shell).
  const workspaceId = useWorkspaceId()
  const lastRows = useLastCount(`mcp-servers:${workspaceId}:${scope ?? ""}`, query.data ? shown.length : undefined)

  // Whether the list was empty last time: an empty list loads as its empty state, not as a table.
  const lastEmpty = useLastCount(
    `mcp-servers-empty:${workspaceId}:${scope ?? ""}`,
    query.isSuccess ? Number(query.data.total === 0) : undefined,
  )
  const empty = (
    <Empty className="py-16">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <RobotIcon />
        </EmptyMedia>
        <EmptyTitle>No MCP servers yet</EmptyTitle>
        <EmptyDescription>
          Let agents use an MCP server on {machine ? machine.alias : "a machine"}.
        </EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <NewMcpServerButton machine={machine} />
      </EmptyContent>
    </Empty>
  )
  if ((query.isSuccess ? query.data.total === 0 : query.isPending && lastEmpty === 1) && !q) return empty
  const remembered = lastEmpty === undefined && query.isPending && !q

  const list = (
    <section className="flex flex-col gap-3">
      <div className="flex items-center gap-2">
        <SearchField value={search} onChange={setSearch} placeholder="Search MCP servers" />
        <div className="ml-auto">
          <NewMcpServerButton machine={machine} />
        </div>
      </div>

      <div>
        <table className="w-full table-fixed text-sm">
          <colgroup>
            <col className="w-[28%]" />
            {!scope && <col className="hidden w-[18%] md:table-column" />}
            <col className="hidden w-[22%] lg:table-column" />
            <col className="hidden w-[14%] sm:table-column" />
            <col className="hidden w-[18%] sm:table-column" />
            <col className="w-12" />
          </colgroup>
          <thead className="border-b border-divider text-left text-xs text-muted-foreground">
            <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
              <th>Name</th>
              {!scope && <th className="hidden md:table-cell">Machine</th>}
              <th className="hidden lg:table-cell">Who can use it</th>
              <th className="hidden sm:table-cell">Tools</th>
              <th className="hidden sm:table-cell">Status</th>
              <th className="w-12" aria-label="Actions" />
            </tr>
          </thead>
          <tbody className="divide-y divide-divider border-b border-divider">
            {query.isPending ? (
              <TableRowsSkeleton
                rows={lastRows}
                columns={[
                  { bar: "w-36" },
                  !scope && { className: "hidden md:table-cell", bar: "w-20" },
                  { className: "hidden lg:table-cell", bar: "w-32" },
                  { className: "hidden sm:table-cell", bar: "w-16" },
                  { className: "hidden sm:table-cell", bar: "w-16" },
                  { empty: true },
                ]}
              />
            ) : (
              shown.map((server) => (
                <Row
                  key={server.id}
                  server={server}
                  machineName={scope ? undefined : (aliasOf(server.machine_id) ?? "")}
                />
              ))
            )}
          </tbody>
        </table>
        {query.data && (
          <ListPager page={query.data.page} size={cursorPageSize} total={query.data.total} go={pages.go} />
        )}
        {query.isError && <LoadError what="MCP servers" error={query.error} retry={() => query.refetch()} />}
        {query.isSuccess && shown.length === 0 && (
          <p className="py-12 text-center text-sm text-muted-foreground">No MCP servers match “{search.trim()}”</p>
        )}
      </div>
    </section>
  )
  return remembered ? (
    <RememberedEmpty name="mcp-servers-empty" empty={empty}>
      {list}
    </RememberedEmpty>
  ) : (
    list
  )
}

function Row({ server, machineName }: { server: McpServer; machineName?: string }) {
  const { entries, dialogs } = useMcpActions(server)
  return (
    <RowMenus
      label={`Actions for ${server.name}`}
      entries={entries}
      dialogs={dialogs}
      row={(actions) => (
        <tr className="group relative transition-colors hover:bg-surface data-popup-open:bg-surface [&>td]:h-14 [&>td]:px-3">
          <td>
            <Link
              href={`/mcp-servers/${encodeURIComponent(server.id)}`}
              className="block truncate-x font-medium trim-cap after:absolute after:inset-0"
            >
              {server.name}
            </Link>
          </td>
          {machineName !== undefined && <td className="hidden truncate md:table-cell">{machineName}</td>}
          <td className="hidden truncate text-muted-foreground lg:table-cell">{mcpAccessLabel(server.access_mode)}</td>
          <td className="hidden whitespace-nowrap text-muted-foreground sm:table-cell">
            {toolsLabel(server.allowed_tools)}
          </td>
          <td className="hidden whitespace-nowrap text-muted-foreground sm:table-cell">
            <TunnelStatus tunnel={server} />
          </td>
          <td className="text-right">{actions}</td>
        </tr>
      )}
    />
  )
}
