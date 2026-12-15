"use client"

import { CopyIcon, PencilSimpleIcon, TerminalWindowIcon, TrashIcon } from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { toast } from "sonner"
import { connectCommand } from "@/lib/mcp-tools"
import type { McpServer } from "@/lib/mcp-servers"
import { deleteTunnel } from "@/lib/tunnels"
import { copyWithToast } from "@/lib/clipboard"
import { ConfirmAction } from "@/components/list-toolbar"
import type { Entry } from "@/components/row-menus"
import { RenameTunnelDialog } from "@/components/tunnels/tunnel-rename"

/**
 * What can be done to an MCP server, shared by its row menu in the list and its page: copy its address or
 * connect command, and (when the caller manages it) rename and delete it. Both go through its tunnel.
 */
export function useMcpActions(server: McpServer, { onDeleted }: { onDeleted?: () => void } = {}) {
  const queryClient = useQueryClient()
  const [deleting, setDeleting] = useState(false)
  const [renaming, setRenaming] = useState(false)
  const refresh = () =>
    queryClient
      .invalidateQueries({ queryKey: ["tunnels"] })
      .then(() => queryClient.invalidateQueries({ queryKey: ["tunnel", server.id] }))

  const entries: Entry[] = [
    { kind: "item", label: "Copy address", icon: CopyIcon, onSelect: () => void copyWithToast(server.url, "Address") },
    {
      kind: "item",
      label: "Copy command",
      icon: TerminalWindowIcon,
      onSelect: () => void copyWithToast(connectCommand(server.name), "Command"),
    },
    ...(server.can_manage
      ? ([
          { kind: "separator" },
          { kind: "item", label: "Rename…", icon: PencilSimpleIcon, onSelect: () => setRenaming(true) },
          { kind: "separator" },
          {
            kind: "item",
            label: "Delete MCP server",
            icon: TrashIcon,
            destructive: true,
            onSelect: () => setDeleting(true),
          },
        ] satisfies Entry[])
      : []),
  ]

  const dialogs = (
    <>
      {renaming && <RenameTunnelDialog tunnel={server} onClose={() => setRenaming(false)} />}
      <ConfirmAction
        open={deleting}
        onOpenChange={setDeleting}
        title={`Delete ${server.name}?`}
        description="Agents can no longer reach it. The server keeps running on its machine."
        action="Delete MCP server"
        pending="Deleting…"
        confirmName={server.name}
        mutation={{
          mutationFn: () => deleteTunnel(server),
          onSuccess: async () => {
            await refresh()
            toast.success(`${server.name} deleted`)
            onDeleted?.()
          },
        }}
      />
    </>
  )

  return { entries, dialogs, openDelete: () => setDeleting(true) }
}
