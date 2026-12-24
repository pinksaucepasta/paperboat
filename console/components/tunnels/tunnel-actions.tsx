"use client"

import {
  ArrowSquareOutIcon,
  CopyIcon,
  InfoIcon,
  MagnifyingGlassIcon,
  PauseIcon,
  PencilSimpleIcon,
  PlayIcon,
  PushPinIcon,
  TrashIcon,
} from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { toast } from "sonner"
import {
  deleteTunnel,
  hostOf,
  isPrivatePort,
  isWebAddress,
  patchTunnel,
  pauseTunnel,
  resumeTunnel,
  tunnelAddress,
  type Tunnel,
} from "@/lib/tunnels"
import { ConfirmAction } from "@/components/list-toolbar"
import type { Entry } from "@/components/row-menus"
import { RenameTunnelDialog } from "@/components/tunnels/tunnel-rename"
import { copyWithToast } from "@/lib/clipboard"
import { errorToast } from "@/components/error-reference"

/**
 * What can be done to a tunnel, shared by its row menu (and right-click) in the list and its
 * page: open or copy its address, pause or resume it, take its time limit off, and delete it.
 */
export function useTunnelActions(tunnel: Tunnel, { onDeleted }: { onDeleted?: () => void } = {}) {
  const queryClient = useQueryClient()
  const [deleting, setDeleting] = useState(false)
  const [renaming, setRenaming] = useState(false)
  const refresh = () =>
    queryClient
      .invalidateQueries({ queryKey: ["tunnels"] })
      .then(() => queryClient.invalidateQueries({ queryKey: ["tunnel", tunnel.id] }))
  const paused = tunnel.desired_state === "paused"
  const page = `/tunnels/${encodeURIComponent(tunnel.id)}`
  const address = tunnelAddress(tunnel)
  const toggle = useMutation({
    mutationFn: () => (paused ? resumeTunnel(tunnel) : pauseTunnel(tunnel)),
    onSuccess: async () => {
      await refresh()
      toast.success(paused ? `${tunnel.name} resumed` : `${tunnel.name} paused`)
    },
    onError: (error) => errorToast(paused ? "Couldn’t resume the tunnel" : "Couldn’t pause the tunnel", error),
  })

  const keep = useMutation({
    mutationFn: () => patchTunnel(tunnel, { expires_at: null }),
    onSuccess: async () => {
      await refresh()
      toast.success(`${tunnel.name} stays until you delete it`)
    },
    onError: (error) => errorToast("Couldn’t remove the time limit", error),
  })

  const entries: Entry[] = [
    ...(isWebAddress(address)
      ? [
          {
            kind: "item" as const,
            label: "Open in browser",
            icon: ArrowSquareOutIcon,
            onSelect: () => window.open(address, "_blank", "noopener"),
          },
        ]
      : []),
    {
      kind: "item",
      label: isPrivatePort(tunnel) ? "Copy command" : "Copy address",
      icon: CopyIcon,
      onSelect: () => void copyWithToast(address, isPrivatePort(tunnel) ? "Command" : "Address"),
    },
    { kind: "item", label: "Details", icon: InfoIcon, href: page },
    ...(isWebAddress(address) && !paused
      ? [{ kind: "item" as const, label: "See requests", icon: MagnifyingGlassIcon, href: `${page}/inspect` }]
      : []),
    { kind: "separator" },
    { kind: "item", label: "Rename…", icon: PencilSimpleIcon, onSelect: () => setRenaming(true) },
    {
      kind: "item",
      label: paused ? "Resume" : "Pause",
      icon: paused ? PlayIcon : PauseIcon,
      onSelect: () => toggle.mutate(),
    },
    ...(tunnel.expires_at
      ? [{ kind: "item" as const, label: "Make permanent", icon: PushPinIcon, onSelect: () => keep.mutate() }]
      : []),
    { kind: "separator" },
    { kind: "item", label: "Delete tunnel", icon: TrashIcon, destructive: true, onSelect: () => setDeleting(true) },
  ]

  const dialogs = (
    <>
      {renaming && <RenameTunnelDialog tunnel={tunnel} onClose={() => setRenaming(false)} />}
      <ConfirmAction
        open={deleting}
        onOpenChange={setDeleting}
        title={`Delete ${tunnel.name}?`}
        description={
          isPrivatePort(tunnel)
            ? "It can no longer be opened with pb."
            : `${hostOf(address)} and its hostnames stop working and the address is released. Remove DNS records for your own domains at your DNS provider.`
        }
        action="Delete tunnel"
        pending="Deleting…"
        confirmName={tunnel.name}
        mutation={{
          mutationFn: () => deleteTunnel(tunnel),
          onSuccess: async () => {
            await refresh()
            toast.success(`${tunnel.name} deleted`)
            onDeleted?.()
          },
        }}
      />
    </>
  )

  return { entries, dialogs, toggle, keep, paused, openDelete: () => setDeleting(true) }
}
