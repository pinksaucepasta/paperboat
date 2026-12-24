"use client"

import { CheckCircleIcon, CircleNotchIcon } from "@phosphor-icons/react"
import { useMutation } from "@tanstack/react-query"
import { useEffect, useEffectEvent, useState } from "react"
import { ufwLine, validRegionId, type Join, type Selfhost, type Server, type ServerPorts } from "@/lib/selfhost"
import { useNow } from "@/lib/use-now"
import { CommandBlock } from "@/components/command-block"
import { ErrorMessage } from "@/components/error-reference"
import { PanelSection } from "@/components/panel-section"
import { ServerLabelFields } from "@/components/selfhost/server-panel"
import { PortTable, ServerPortsSection } from "@/components/selfhost/server-ports"
import { ServerRuns } from "@/components/selfhost/server-runs"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Skeleton } from "@/components/ui/skeleton"

/** The dialog scrolls; its buttons stay at the bottom edge. */
const pinned = "sticky -bottom-4 z-10 -mx-4 -mb-4 border-t border-divider bg-popover p-4"

/** The first number that is free among the IDs of the region's servers. */
function nextNumber(region: string, servers: Server[]) {
  const taken = new Set(servers.map((server) => server.id))
  let n = 1
  while (taken.has(`${region}-${n}`)) n++
  return n
}

/**
 * Add server: its name and ID (suggested) and the ports it needs, then one line to run on it, which installs pbh and adds it here.
 * The same dialog follows it: it waits, and once the server is added shows what it runs and which ports answer. Closing it
 * changes nothing; the server appears in the region's list anyway.
 */
export function AddServerDialog({
  source,
  title,
  region,
  servers,
  onClose,
}: {
  source: Selfhost
  title: string
  region: { id: string; name: string }
  servers: Server[]
  onClose: () => void
}) {
  const [join, setJoin] = useState<Join>()
  const [suggested] = useState(() => nextNumber(region.id, servers))
  const [name, setName] = useState(`${region.name} ${suggested}`)
  const [id, setId] = useState(`${region.id.slice(0, 36)}-${suggested}`)
  const ports = source.usePorts()
  const create = useMutation({
    mutationFn: () => source.createJoin({ region: region.id, id, name: name.trim() }),
    onSuccess: setJoin,
  })
  const ready = Boolean(name.trim()) && validRegionId(id)
  return (
    <Dialog open onOpenChange={(open) => !open && !create.isPending && onClose()}>
      <DialogContent className="max-h-[90dvh] gap-5 overflow-y-auto sm:max-w-xl">
        {join ? (
          <Adding
            key={join.join_id}
            join={join}
            source={source}
            name={name.trim()}
            onAgain={() => setJoin(undefined)}
            onClose={onClose}
          />
        ) : (
          <form
            className="flex min-w-0 flex-col gap-5 text-sm"
            onSubmit={(event) => {
              event.preventDefault()
              if (ready && !create.isPending) create.mutate()
            }}
          >
            <DialogHeader>
              <DialogTitle>{title}</DialogTitle>
            </DialogHeader>
            <p className="text-muted-foreground">
              A Linux server with a public IP address: Ubuntu 22.04 or newer, or Debian 12 or newer.
            </p>
            <ServerLabelFields
              name={name}
              id={id}
              onName={(value) => {
                create.reset()
                setName(value)
              }}
              onId={(value) => {
                create.reset()
                setId(value)
              }}
            />
            <PanelSection title="Ports it needs">
              {ports ? <PortTable ports={ports} noun={source.noun} /> : <Skeleton className="h-[25rem] w-full" />}
              <p className="text-muted-foreground">
                The installer opens these in the {source.noun}’s own firewall. If your cloud provider has one too (security
                group), allow them there, from any address. To open them yourself with ufw:
              </p>
              {ports ? <CommandBlock command={ufwLine(ports)} /> : <Skeleton className="h-11 w-full" />}
            </PanelSection>
            {create.isError && (
              <p className="text-destructive">
                <ErrorMessage error={create.error} />
              </p>
            )}
            <DialogFooter className={pinned}>
              <Button type="button" variant="secondary" size="lg" onClick={onClose} disabled={create.isPending}>
                Cancel
              </Button>
              <Button type="submit" size="lg" disabled={!ready || create.isPending}>
                {create.isPending ? "Making the line…" : "Get the install line"}
              </Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}

/** The install line and the wait for it; once the server is added, what it runs and its ports. */
function Adding({
  join,
  source,
  name,
  onAgain,
  onClose,
}: {
  join: Join
  source: Selfhost
  name: string
  onAgain: () => void
  onClose: () => void
}) {
  const progress = source.useJoin(join.join_id)
  const servers = source.useServers() ?? []
  const added = progress?.server_id
  const server = servers.find((item) => item.server_id === added)
  const expired = useNow() > Date.parse(join.expires_at) && !added
  const refresh = useEffectEvent(() => void source.refresh())
  useEffect(() => {
    if (added) refresh()
  }, [added])
  if (server)
    return (
      <div className="flex min-w-0 flex-col gap-6 text-sm">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <CheckCircleIcon weight="fill" className="size-5 shrink-0 text-success" />
            <span className="min-w-0 truncate">{server.name} is added</span>
          </DialogTitle>
        </DialogHeader>
        <ServerRuns source={source} server={server} servers={servers} />
        <ServerPortsSection source={source} server={server} />
        <DialogFooter className={pinned}>
          <Button size="lg" onClick={onClose}>
            Done
          </Button>
        </DialogFooter>
      </div>
    )
  return (
    <div className="flex min-w-0 flex-col gap-5 text-sm">
      <DialogHeader>
        <DialogTitle>Run this on {name}</DialogTitle>
      </DialogHeader>
      {expired ? (
        <p>This install line has expired. It was good for one hour.</p>
      ) : (
        <>
          <div className="flex flex-col gap-2">
            <CommandBlock command={join.command ?? ""} label="Copy install line" />
            <p className="text-muted-foreground">
              It installs Paperboat and adds this {source.noun}. It works once, for one hour, and is shown only here.
            </p>
          </div>
          <div className="flex items-start gap-3 border-t border-divider pt-4" role="status">
            <CircleNotchIcon className="size-5 shrink-0 animate-spin text-muted-foreground" />
            <div className="flex min-w-0 flex-col gap-0.5">
              <p className="font-medium">{added ? "Added. Loading it…" : `Waiting for the ${source.noun}`}</p>
              <p className="text-muted-foreground" data-join-failure={progress?.failure ? "" : undefined}>
                {progress?.failure || "This takes a few minutes. Then you choose here what it runs."}
              </p>
              {progress?.ports && !added && (
                <p className="text-muted-foreground">It checks again by itself every few seconds.</p>
              )}
            </div>
          </div>
          {progress?.ports && !added && <WaitingPorts ports={progress.ports} noun={source.noun} />}
        </>
      )}
      <DialogFooter className={pinned}>
        <Button type="button" variant="secondary" size="lg" onClick={onClose}>
          Close
        </Button>
        {expired && (
          <Button size="lg" onClick={onAgain}>
            Get a new line
          </Button>
        )}
      </DialogFooter>
    </div>
  )
}

/**
 * The ports while the server waits to be added. It has not reported yet, so nobody knows whose firewall blocks a closed one:
 * the line that opens it on the server is offered, no more.
 */
function WaitingPorts({ ports, noun }: { ports: ServerPorts; noun: Selfhost["noun"] }) {
  const closed = ports.rules.filter((port) => port.state === "closed")
  return (
    <>
      {closed.length > 0 && (
        <div className="flex flex-col gap-2" data-closed>
          <p>
            To open {closed.length > 1 ? "them" : "it"} in the {noun}’s own firewall with ufw:
          </p>
          <CommandBlock command={ufwLine(closed)} />
        </div>
      )}
      <PortTable ports={ports.rules} noun={noun} checked />
    </>
  )
}
