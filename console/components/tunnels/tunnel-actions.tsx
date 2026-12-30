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
  StopIcon,
  TrashIcon,
} from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import {
  canMakePermanent,
  deleteTunnel,
  hostOf,
  isPrivatePort,
  isTemporary,
  isWebAddress,
  patchTunnel,
  pauseTunnel,
  resumeTunnel,
  stopTunnel,
  tunnelAddress,
  type Tunnel,
} from "@/lib/tunnels"
import { ConfirmAction } from "@/components/list-toolbar"
import type { Entry } from "@/components/row-menus"
import { MakePermanentDialog } from "@/components/tunnels/make-permanent"
import { RenameTunnelDialog } from "@/components/tunnels/tunnel-rename"
import { isOver } from "@/components/tunnels/tunnel-status"
import { copyWithToast } from "@/lib/clipboard"
import { errorToast } from "@/components/error-reference"
import { useNow } from "@/lib/use-now"
import { useShellState } from "@/lib/use-shell-state"

/**
 * What can be done to a tunnel, shared by its row menu (and right-click) in the list and its
 * page: open or copy its address, pause or resume it, take its time limit off, and delete it. A temporary one is
 * stopped instead of paused or deleted (resumed when the plan paused it). One that ended, of either kind, only has its page.
 */
export function useTunnelActions(tunnel: Tunnel, { onDeleted }: { onDeleted?: () => void } = {}) {
  const queryClient = useQueryClient()
  const key = `tunnels/tunnel-actions.tsx:${tunnel.id}`
  const [deleting, setDeleting] = useShellState(`${key}:deleting`, false)
  const [renaming, setRenaming] = useShellState(`${key}:renaming`, false)
  const [naming, setNaming] = useShellState(`${key}:naming`, false)
  const temporary = isTemporary(tunnel)
  const over = isOver(tunnel, useNow(30_000))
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

  // A temporary one gets its name with it, in a dialog.
  const makePermanent = temporary
    ? canMakePermanent(tunnel) && !over
      ? () => setNaming(true)
      : undefined
    : tunnel.expires_at && !over
      ? () => keep.mutate()
      : undefined

  const details: Entry = { kind: "item", label: "Details", icon: InfoIcon, href: page }
  const live: Entry[] = [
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
    details,
    ...(isWebAddress(address) && !paused
      ? [{ kind: "item" as const, label: "See requests", icon: MagnifyingGlassIcon, href: `${page}/inspect` }]
      : []),
    { kind: "separator" },
    ...(temporary
      ? []
      : [{ kind: "item" as const, label: "Rename", icon: PencilSimpleIcon, onSelect: () => setRenaming(true) }]),
    // Only the plan pauses a temporary one, and then it can be started again.
    ...(temporary && !paused
      ? []
      : [
          {
            kind: "item" as const,
            label: paused ? "Resume" : "Pause",
            icon: paused ? PlayIcon : PauseIcon,
            onSelect: () => toggle.mutate(),
          },
        ]),
    ...(makePermanent
      ? [
          {
            kind: "item" as const,
            label: temporary ? "Make permanent" : "Make permanent",
            icon: PushPinIcon,
            onSelect: makePermanent,
          },
        ]
      : []),
    ...(temporary ? [] : [{ kind: "separator" as const }]),
    {
      kind: "item",
      label: temporary ? "Stop tunnel" : "Delete tunnel",
      icon: temporary ? StopIcon : TrashIcon,
      destructive: true,
      onSelect: () => setDeleting(true),
    },
  ]
  const entries = over ? [details] : live

  const dialogs = (
    <>
      {renaming && <RenameTunnelDialog tunnel={tunnel} onClose={() => setRenaming(false)} />}
      {naming && temporary && <MakePermanentDialog tunnel={tunnel} onClose={() => setNaming(false)} />}
      {temporary ? (
        <ConfirmAction
          open={deleting}
          onOpenChange={setDeleting}
          title="Stop this tunnel?"
          description={`${hostOf(address)} stops working right away. The app on the machine keeps running.`}
          action="Stop tunnel"
          pending="Stopping…"
          mutation={{
            mutationFn: () => stopTunnel(tunnel.id),
            onSuccess: async () => {
              await refresh()
              toast.success("Tunnel stopped")
            },
          }}
        />
      ) : (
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
      )}
    </>
  )

  return {
    entries,
    dialogs,
    toggle,
    makePermanent,
    keeping: keep.isPending,
    paused,
    over,
    openDelete: () => setDeleting(true),
  }
}
