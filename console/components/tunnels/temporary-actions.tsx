"use client"

import {
  ArrowSquareOutIcon,
  CopyIcon,
  InfoIcon,
  MagnifyingGlassIcon,
  PushPinIcon,
  StopIcon,
} from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { canMakePermanent, hostOf, stopTunnel, tunnelQuery, type TemporaryTunnel } from "@/lib/tunnels"
import { copyWithToast } from "@/lib/clipboard"
import { useShellState } from "@/lib/use-shell-state"
import { ConfirmAction } from "@/components/list-toolbar"
import type { Entry } from "@/components/row-menus"
import { MakePermanentDialog } from "@/components/tunnels/make-permanent"

/** What can be done to a temporary tunnel in its row's menu, as `useTunnelActions` for a lasting one; one that ended only has its page. */
export function useTemporaryActions(tunnel: TemporaryTunnel, live: boolean) {
  const [stopping, setStopping] = useShellState(`tunnels/temporary-actions.tsx:stopping:${tunnel.id}`, false)
  const [keeping, setKeeping] = useShellState(`tunnels/temporary-actions.tsx:keeping:${tunnel.id}`, false)
  const page = `/tunnels/${encodeURIComponent(tunnel.id)}`
  const details: Entry = { kind: "item", label: "Details", icon: InfoIcon, href: page }
  const entries: Entry[] = live
    ? [
        {
          kind: "item",
          label: "Open",
          icon: ArrowSquareOutIcon,
          onSelect: () => window.open(tunnel.stable_endpoint, "_blank", "noopener"),
        },
        {
          kind: "item",
          label: "Copy address",
          icon: CopyIcon,
          onSelect: () => void copyWithToast(tunnel.stable_endpoint, "Address"),
        },
        details,
        { kind: "item", label: "See requests", icon: MagnifyingGlassIcon, href: `${page}/inspect` },
        { kind: "separator" },
        ...(canMakePermanent(tunnel)
          ? [
              {
                kind: "item" as const,
                label: "Make permanent…",
                icon: PushPinIcon,
                onSelect: () => setKeeping(true),
              },
            ]
          : []),
        { kind: "item", label: "Stop tunnel", icon: StopIcon, destructive: true, onSelect: () => setStopping(true) },
      ]
    : [details]
  const dialogs = (
    <>
      <StopTunnel tunnel={tunnel} open={stopping} onOpenChange={setStopping} />
      {keeping && <MakePermanentDialog tunnel={tunnel} onClose={() => setKeeping(false)} />}
    </>
  )
  return { entries, dialogs }
}

/** Confirms and stops a temporary tunnel, from its row or its page. */
export function StopTunnel({
  tunnel,
  open,
  onOpenChange,
}: {
  tunnel: TemporaryTunnel
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const queryClient = useQueryClient()
  return (
    <ConfirmAction
      open={open}
      onOpenChange={onOpenChange}
      title="Stop this tunnel?"
      description={`${hostOf(tunnel.stable_endpoint)} stops working right away. The app on the machine keeps running.`}
      action="Stop tunnel"
      pending="Stopping…"
      mutation={{
        mutationFn: () => stopTunnel(tunnel.id),
        onSuccess: async () => {
          await Promise.all([
            queryClient.invalidateQueries({ queryKey: ["tunnels"] }),
            queryClient.invalidateQueries({ queryKey: tunnelQuery(tunnel.id).queryKey }),
          ])
          toast.success("Tunnel stopped")
        },
      }}
    />
  )
}
