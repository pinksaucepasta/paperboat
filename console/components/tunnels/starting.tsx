"use client"

import { CircleNotchIcon, WarningCircleIcon } from "@phosphor-icons/react"
import { useQuery } from "@tanstack/react-query"
import { useState } from "react"
import { ended, isRouting, isTemporary, tunnelPoll, tunnelQuery } from "@/lib/tunnels"
import { useNow } from "@/lib/use-now"
import { LinkLive } from "@/components/tunnels/link-live"
import { CertificateFirst } from "@/components/tunnels/trust-certificate"
import { Button } from "@/components/button"
import { whoCanOpen } from "@/components/tunnels/free-browser-gate"
import { ErrorMessage } from "@/components/error-reference"

/** Follows a new temporary tunnel until its address answers (or it fails), then shows the address. */
export function Starting({
  id,
  machineName,
  port,
  ownCertificate = false,
  note,
  label = "Your tunnel",
  onDone,
}: {
  id: string
  machineName: string
  /** The port it forwards to; absent for a shared file, which the machine serves itself. */
  port?: number
  /** It may show a certificate that its owner has to trust first. */
  ownCertificate?: boolean
  /** A line under the address, such as what a shared file needs. */
  note?: React.ReactNode
  /** What went live, for the heading ("report.html is live"); a plain tunnel otherwise. */
  label?: string
  onDone: () => void
}) {
  // eslint-disable-next-line no-restricted-syntax -- this dialog opens on a click, never in a server render
  const startedAt = useState(() => Date.now())[0]
  const now = useNow(1_000)
  const query = useQuery({ ...tunnelQuery(id), refetchInterval: tunnelPoll(1_000, true) })
  const data = query.data && isTemporary(query.data) ? query.data : undefined
  // A ready tunnel stops polling, so judge its deadline against when it was last read rather than a ticking clock.
  const failed = data && ended(data, data.lease.state === "ready" ? query.dataUpdatedAt : now)

  if (failed || (query.isError && !(data && isRouting(data)))) {
    return (
      <div className="flex flex-col items-center gap-3 py-4 text-center">
        <WarningCircleIcon weight="fill" className="size-10 text-destructive" />
        <p className="font-medium">The tunnel didn’t start</p>
        <p className="text-sm text-muted-foreground">
          {query.isError ? (
            <ErrorMessage error={query.error} />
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

  if (data && isRouting(data)) {
    return (
      <CertificateFirst id={id} name={machineName} ask={ownCertificate} onDone={onDone}>
        <LinkLive
          title={`${label} is live`}
          endpoint={data.stable_endpoint}
          who={whoCanOpen(data)}
          note={note}
          waiting={
            port !== undefined && data.lease.state === "origin_unavailable"
              ? `Nothing answers on port ${port} on ${machineName} yet. Start your app.`
              : undefined
          }
          onDone={onDone}
        />
      </CertificateFirst>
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
