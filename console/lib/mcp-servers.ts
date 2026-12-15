"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, type Data } from "@/lib/api"
import { cursorPage } from "@/lib/cursor-pages"
import { keepWithinWorkspace, queryKeys } from "@/lib/query-keys"
import { change } from "@/lib/tunnels"

/*
 * The server's MCP server API. An MCP server is a tunnel under the same id: reading the list and the
 * allowed tools is here; renaming, deleting and attaching to a team are the tunnel's (`/v1/tunnels/{id}`).
 */

export type McpServer = Data<"/v1/mcp-servers">["items"][number]

const serverPath = (id: string) => `mcp-servers/${encodeURIComponent(id)}`

/** One page of the workspace's MCP servers, searched and counted by the server; `machine` narrows it to one machine's. */
export const mcpServersPageQuery = (options: { workspace: string; q: string; page: number; machine?: string }) =>
  queryOptions({
    queryKey: queryKeys.mcpServersPage(options.workspace, options),
    queryFn: ({ signal }) =>
      cursorPage<McpServer>(
        "mcp-servers",
        {
          workspace: options.workspace,
          ...(options.q && { q: options.q }),
          ...(options.machine && { machine_id: options.machine }),
        },
        options.page,
        signal,
      ),
    placeholderData: keepWithinWorkspace(options.workspace),
    refetchInterval: 15_000,
  })

/** Under ["tunnel", id], so every change to the tunnel (rename, delete) refreshes it. */
export const mcpServerKey = (id: string) => ["tunnel", id, "mcp"] as const

export const mcpServerQuery = (id: string) =>
  queryOptions({
    queryKey: mcpServerKey(id),
    queryFn: ({ signal }) => api<McpServer>(serverPath(id), { signal }),
    refetchInterval: 10_000,
  })

/** Sets the tools agents may call: names, or null for every tool. A server changed since it was read answers 412. */
export const patchAllowedTools = (server: Pick<McpServer, "id" | "etag">, allowed_tools: string[] | null) =>
  change<McpServer>(serverPath(server.id), "PATCH", { etag: server.etag, body: { allowed_tools } })
