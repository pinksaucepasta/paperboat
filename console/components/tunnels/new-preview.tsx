"use client"

import { CircleNotchIcon, PlusIcon, WarningCircleIcon } from "@phosphor-icons/react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { useWorkspace, type Machine } from "@/lib/api"
import { createPreview, isRouting, previewPoll, previewQuery } from "@/lib/tunnels"
import { useTrack } from "@/lib/analytics"
import { useNow } from "@/lib/use-now"
import { alsoAt, LinkSettings, useLinkSettings } from "@/components/tunnels/link-settings"
import { canPreview } from "@/components/tunnels/machine-choice"
import { LinkLive } from "@/components/tunnels/link-live"
import { isLimitReached, LimitReached } from "@/components/limit-reached"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { whoCanOpen } from "@/components/tunnels/free-browser-gate"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/**
 * The New preview button. With `onOpen` it only asks to open the dialog, which the caller mounts where a
 * change of the page around the button cannot unmount it (the Previews page swaps its empty state for the
 * list as the first preview appears, P9); without it the button keeps its own dialog.
 */
export function NewPreviewButton({ machine, onOpen }: { machine?: Machine; onOpen?: () => void }) {
  const [open, setOpen] = useShellState("tunnels/new-preview.tsx:open", false)
  return (
    <>
      <Button size="lg" onClick={() => (onOpen ? onOpen() : setOpen(true))}>
        <PlusIcon data-icon="inline-start" />
        New preview
      </Button>
      {/* Mounted only while open, so each opening starts from a clean form. */}
      {!onOpen && open && <NewPreviewDialog machine={machine} onClose={() => setOpen(false)} />}
    </>
  )
}

/**
 * Pick a machine and a port; the preview starts on that machine and the dialog stays open until
 * its address answers, then hands you the address.
 */
export function NewPreviewDialog({ machine, onClose }: { machine?: Machine; onClose: () => void }) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const settings = useLinkSettings("preview", canPreview, machine)
  const { machines, target, port, access, hours, own, hostname } = settings

  // Why Create is off when it is about the machine; a wrong port shows on its field.
  const problem = !machines
    ? undefined
    : !target
      ? machines.length
        ? "None of your machines can run a preview right now. Bring one online first."
        : "Add a machine first. Previews run on it."
      : canPreview(target)
        ? undefined
        : target.online
          ? `${target.alias} can’t run previews.`
          : `${target.alias} is offline. Bring it online or choose another machine.`

  const track = useTrack()
  const create = useMutation({
    mutationFn: () =>
      createPreview({
        machineId: target!.id,
        workspace: workspace?.id ?? "personal",
        port: port.value,
        access,
        hours,
        hostname: own ? hostname : undefined,
      }),
    onSuccess: () => {
      track("preview_created", { workspace_kind: workspace?.kind ?? "personal", access, own_address: own })
      return queryClient.invalidateQueries({ queryKey: ["previews"] })
    },
  })
  const ready = Boolean(workspace && target && canPreview(target) && port.value && settings.addressReady)

  return (
    <Dialog open onOpenChange={(next) => !next && !create.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>New preview</DialogTitle>
        </DialogHeader>
        {create.data ? (
          <Starting
            id={create.data}
            machineName={target?.alias ?? "the machine"}
            port={port.value}
            note={own ? alsoAt(hostname) : undefined}
            onDone={onClose}
          />
        ) : (
          <form
            className="flex min-w-0 flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              if (ready) create.mutate()
            }}
          >
            <LinkSettings settings={settings} usable={canPreview} problem={problem} />
            {isLimitReached(create.error) ? (
              <LimitReached error={create.error} />
            ) : (
              create.isError && (
                <p className="text-sm text-destructive">
                  <ErrorMessage error={create.error} />
                </p>
              )
            )}
            <DialogFooter>
              <Button type="button" variant="secondary" size="lg" onClick={onClose} disabled={create.isPending}>
                Cancel
              </Button>
              <Button type="submit" size="lg" disabled={!ready || create.isPending}>
                {create.isPending ? "Creating…" : "Create preview"}
              </Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}

/** Follows a new preview until its address answers (or it fails), then shows the address. */
export function Starting({
  id,
  machineName,
  port,
  note,
  label = "Preview",
  onDone,
}: {
  id: string
  machineName: string
  /** The port it forwards to; absent for a shared file, which the machine serves itself. */
  port?: number
  /** A line under the address, such as how a shared file opens. */
  note?: string
  /** What went live, for the heading ("report.html is live"); a plain preview otherwise. */
  label?: string
  onDone: () => void
}) {
  // eslint-disable-next-line no-restricted-syntax -- this dialog opens on a click, never in a server render
  const startedAt = useState(() => Date.now())[0]
  const now = useNow(1_000)
  const preview = useQuery({
    ...previewQuery(id),
    refetchInterval: previewPoll(1_000, true),
  })
  const data = preview.data
  const failed = data && (data.state === "expired" || data.state === "stopped" || data.allocation_state === "failed")

  if (data && isRouting(data)) {
    return (
      <LinkLive
        label={label}
        endpoint={data.endpoint}
        who={whoCanOpen(data)}
        note={note}
        waiting={
          port !== undefined && data.origin_state === "unavailable"
            ? `Nothing answers on port ${port} on ${machineName} yet. Start your app and reload.`
            : undefined
        }
        onDone={onDone}
      />
    )
  }

  if (failed || preview.isError) {
    return (
      <div className="flex flex-col items-center gap-3 py-4 text-center">
        <WarningCircleIcon weight="fill" className="size-10 text-destructive" />
        <p className="font-medium">The preview didn’t start</p>
        <p className="text-sm text-muted-foreground">
          {preview.isError ? (
            <ErrorMessage error={preview.error} />
          ) : (
            `Couldn’t start the preview on ${machineName}. Check that ${machineName} is online and try again.`
          )}
        </p>
        <Button variant="secondary" size="lg" className="mt-1" onClick={onDone}>
          Close
        </Button>
      </div>
    )
  }

  return (
    <div className="flex flex-col items-center gap-3 py-8 text-center" role="status">
      <CircleNotchIcon className="size-6 animate-spin text-muted-foreground" />
      <p className="text-sm text-muted-foreground">
        {now - startedAt > 30_000 ? `Still waiting for ${machineName}…` : `Starting the preview on ${machineName}…`}
      </p>
    </div>
  )
}
