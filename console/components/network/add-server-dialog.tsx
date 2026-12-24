"use client"

import { CheckCircleIcon, CircleNotchIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useEffect, useState } from "react"
import { useApiQuery, type Workspace } from "@/lib/api"
import {
  createJoin,
  joinQuery,
  portsQuery,
  refreshNetwork,
  scopeOf,
  serversQuery,
  ufwLine,
  validRegionId,
  type Join,
  type Region,
  type Server,
} from "@/lib/network"
import { useNow } from "@/lib/use-now"
import { CommandBlock } from "@/components/command-block"
import { ErrorMessage } from "@/components/error-reference"
import { ServerLabelFields } from "@/components/network/server-panel"
import { PortTable, ServerPortsSection } from "@/components/network/server-ports"
import { ServerRuns } from "@/components/network/server-runs"
import { PanelSection } from "@/components/services/panel-section"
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
  workspace,
  region,
  servers,
  onClose,
}: {
  workspace: Workspace
  region: Region
  servers: Server[]
  onClose: () => void
}) {
  const [join, setJoin] = useState<Join>()
  const [suggested] = useState(() => nextNumber(region.id, servers))
  const [name, setName] = useState(`${region.name} ${suggested}`)
  const [id, setId] = useState(`${region.id.slice(0, 36)}-${suggested}`)
  const ports = useApiQuery(portsQuery)
  const create = useMutation({
    mutationFn: () => createJoin(scopeOf(workspace), { region: region.id, id, name: name.trim() }),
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
            workspace={workspace}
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
              <DialogTitle>Add node to {region.name}</DialogTitle>
            </DialogHeader>
            <p className="text-muted-foreground">
              A Linux machine with a public IP address: Ubuntu 22.04 or newer, or Debian 12 or newer.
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
              {ports.data ? <PortTable ports={ports.data} /> : <Skeleton className="h-[25rem] w-full" />}
              <p className="text-muted-foreground">
                The installer opens these in the node’s own firewall. If your cloud provider has one too (security
                group), allow them there, from any address. To open them yourself with ufw:
              </p>
              {ports.data ? <CommandBlock command={ufwLine(ports.data)} /> : <Skeleton className="h-11 w-full" />}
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
  workspace,
  name,
  onAgain,
  onClose,
}: {
  join: Join
  workspace: Workspace
  name: string
  onAgain: () => void
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const progress = useApiQuery(joinQuery(join.join_id)).data
  const servers = useApiQuery(serversQuery(scopeOf(workspace))).data ?? []
  const added = progress?.server_id
  const server = servers.find((item) => item.server_id === added)
  const expired = useNow() > Date.parse(join.expires_at) && !added
  useEffect(() => {
    if (added) void refreshNetwork(queryClient)
  }, [added, queryClient])
  if (server)
    return (
      <div className="flex min-w-0 flex-col gap-6 text-sm">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <CheckCircleIcon weight="fill" className="size-5 shrink-0 text-success" />
            <span className="min-w-0 truncate">{server.name} is added</span>
          </DialogTitle>
        </DialogHeader>
        <ServerRuns server={server} servers={servers} workspace={workspace} />
        <ServerPortsSection manage scope={scopeOf(workspace)} server={server} />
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
              It installs Paperboat and adds this server. It works once, for one hour, and is shown only here.
            </p>
          </div>
          <div className="flex items-start gap-3 border-t border-divider pt-4" role="status">
            <CircleNotchIcon className="size-5 shrink-0 animate-spin text-muted-foreground" />
            <div className="flex min-w-0 flex-col gap-0.5">
              <p className="font-medium">{added ? "Added. Loading it…" : "Waiting for the node"}</p>
              <p className="text-muted-foreground" data-join-failure={progress?.failure ? "" : undefined}>
                {progress?.failure || "This takes a few minutes. Then you choose here what it runs."}
              </p>
            </div>
          </div>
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
