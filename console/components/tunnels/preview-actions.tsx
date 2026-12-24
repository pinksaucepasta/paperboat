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
import { canMakePermanent, hostOf, isWebAddress, previewQuery, stopPreview, type Preview } from "@/lib/tunnels"
import { copyWithToast } from "@/lib/clipboard"
import { useShellState } from "@/lib/use-shell-state"
import { ConfirmAction } from "@/components/list-toolbar"
import type { Entry } from "@/components/row-menus"
import { MakePermanentDialog } from "@/components/tunnels/make-permanent"

/** What can be done to a preview in its row's menu, as `useTunnelActions` for a tunnel; one that ended only has its page. */
export function usePreviewActions(preview: Preview, live: boolean) {
  const [stopping, setStopping] = useShellState(`tunnels/preview-actions.tsx:stopping:${preview.id}`, false)
  const [keeping, setKeeping] = useShellState(`tunnels/preview-actions.tsx:keeping:${preview.id}`, false)
  const page = `/previews/${encodeURIComponent(preview.id)}`
  const details: Entry = { kind: "item", label: "Details", icon: InfoIcon, href: page }
  const entries: Entry[] = live
    ? [
        ...(isWebAddress(preview.endpoint)
          ? [
              {
                kind: "item" as const,
                label: "Open in browser",
                icon: ArrowSquareOutIcon,
                onSelect: () => window.open(preview.endpoint, "_blank", "noopener"),
              },
            ]
          : []),
        {
          kind: "item",
          label: "Copy address",
          icon: CopyIcon,
          onSelect: () => void copyWithToast(preview.endpoint, "Address"),
        },
        details,
        { kind: "item", label: "See requests", icon: MagnifyingGlassIcon, href: `${page}/inspect` },
        { kind: "separator" },
        ...(canMakePermanent(preview)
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
      <StopPreview preview={preview} open={stopping} onOpenChange={setStopping} />
      {keeping && <MakePermanentDialog preview={preview} onClose={() => setKeeping(false)} />}
    </>
  )
  return { entries, dialogs }
}

/** Confirms and stops a preview, from its row or its page. */
export function StopPreview({
  preview,
  open,
  onOpenChange,
}: {
  preview: Preview
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const queryClient = useQueryClient()
  return (
    <ConfirmAction
      open={open}
      onOpenChange={onOpenChange}
      title="Stop this tunnel?"
      description={`${hostOf(preview.endpoint)} stops working right away. The app on the machine keeps running.`}
      action="Stop tunnel"
      pending="Stopping…"
      mutation={{
        mutationFn: () => stopPreview(preview.id),
        onSuccess: async () => {
          await Promise.all([
            queryClient.invalidateQueries({ queryKey: ["tunnels"] }),
            queryClient.invalidateQueries({ queryKey: previewQuery(preview.id).queryKey }),
          ])
          toast.success("Tunnel stopped")
        },
      }}
    />
  )
}
