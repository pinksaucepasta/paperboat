"use client"

import { CircleNotchIcon, WarningCircleIcon } from "@phosphor-icons/react"
import { useQuery } from "@tanstack/react-query"
import { useState } from "react"
import { isRouting, previewPoll, previewQuery } from "@/lib/tunnels"
import { useNow } from "@/lib/use-now"
import { LinkLive } from "@/components/tunnels/link-live"
import { Button } from "@/components/ui/button"
import { whoCanOpen } from "@/components/tunnels/free-browser-gate"
import { ErrorMessage } from "@/components/error-reference"

/** Follows a new tunnel that ends by itself (a preview) until its address answers (or it fails), then shows the address. */
export function Starting({
  id,
  machineName,
  port,
  note,
  label = "Your tunnel",
  onDone,
}: {
  id: string
  machineName: string
  /** The port it forwards to; absent for a shared file, which the machine serves itself. */
  port?: number
  /** A line under the address, such as how a shared file opens. */
  note?: React.ReactNode
  /** What went live, for the heading ("report.html is live"); a plain tunnel otherwise. */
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
        title={`${label} is live`}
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
        <p className="font-medium">The tunnel didn’t start</p>
        <p className="text-sm text-muted-foreground">
          {preview.isError ? (
            <ErrorMessage error={preview.error} />
          ) : (
            `Couldn’t start the tunnel on ${machineName}. Check that ${machineName} is online and try again.`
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
        {now - startedAt > 30_000 ? `Still waiting for ${machineName}…` : `Starting the tunnel on ${machineName}…`}
      </p>
    </div>
  )
}
