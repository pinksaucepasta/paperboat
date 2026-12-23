"use client"

import { CircleNotchIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient, type QueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { flushSync } from "react-dom"
import { ApiError, useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { addDomain, createPreview, createTunnel, routesQuery, tunnelQuery, type Tunnel } from "@/lib/tunnels"
import { queryKeys } from "@/lib/query-keys"
import { useTrack } from "@/lib/analytics"
import { useNow } from "@/lib/use-now"
import { useShellState } from "@/lib/use-shell-state"
import { alsoAt, LinkSettings, madeUpName, useLinkSettings } from "@/components/tunnels/link-settings"
import { LinkLive } from "@/components/tunnels/link-live"
import { Starting } from "@/components/tunnels/starting"
import { MorePorts, needsConfirmation, PortLive, serviceName, type Service } from "@/components/tunnels/port-service"
import { PortDnsRecord } from "@/components/domains/dns-records"
import { isLimitReached, LimitReached } from "@/components/limit-reached"
import { ErrorMessage } from "@/components/error-reference"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { whoCanOpen } from "@/components/tunnels/free-browser-gate"

/** Creates the tunnel under the first free name: "homelab-3000", "homelab-3000-2" and so on. */
async function createNamed(input: Parameters<typeof createTunnel>[0]) {
  for (let nth = 1; ; nth++) {
    try {
      return await createTunnel({ ...input, name: nth === 1 ? input.name : `${input.name}-${nth}` })
    } catch (error) {
      if (nth === 20 || !(error instanceof ApiError && error.code === "tunnel_name_conflict")) throw error
    }
  }
}

/**
 * The one way to share something running on a machine: type its port, and the dialog follows it until its address
 * answers, then hands you the address. The machine creates the tunnel itself (the control plane accepts only its
 * signed request), and an address on your domain is added to it.
 */
export function NewTunnelDialog({ machine, onClose }: { machine?: Machine; onClose: () => void }) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const settings = useLinkSettings(machine)
  const { kind, target, port, service, access, hours, subdomain, hostname } = settings

  const [privately, setPrivately] = useShellState("tunnels/new-tunnel.tsx:privately", false)
  const track = useTrack()
  const create = useMutation({
    mutationFn: async (sent: { origin: string; acknowledge: boolean }) => {
      const wanted = { machineId: target!.id, workspace: workspace?.id ?? "personal", port: port.value, access, hours }
      if (kind === "preview") return { preview: await createPreview({ ...wanted, hostname }) }
      const tunnel = await createNamed({
        ...wanted,
        name: madeUpName(target!.alias, port.value, subdomain || hostname),
        subdomain,
        scheme: service === "web" ? "http" : service === "both" ? "tcp" : service,
        region: settings.region.chosen,
        alsoUdp: service === "both",
        acknowledge: sent.acknowledge,
      })
      // The tunnel exists from here on: a domain that could not be added is said beside it, not instead of it.
      const domainError = hostname ? await addOwnAddress(queryClient, tunnel.id, hostname) : undefined
      return { tunnel, domainError }
    },
    onSuccess: ({ tunnel }) => {
      const workspace_kind = workspace?.kind ?? "personal"
      if (!tunnel) return track("preview_created", { workspace_kind, access, own_address: Boolean(hostname) })
      track("tunnel_created", { workspace_kind, access })
      queryClient.setQueryData(tunnelQuery(tunnel.id).queryKey, tunnel)
    },
    // Also after an error: a machine that stopped answering may have created it.
    onSettled: () =>
      Promise.all([
        queryClient.invalidateQueries({ queryKey: ["tunnels"] }),
        hostname && workspace && queryClient.invalidateQueries({ queryKey: queryKeys.workspaceDomains(workspace.id) }),
      ]),
  })
  const origin = `${service}:${port.value}`
  // The yes is for the service the warning was about, not for one typed since.
  const confirming = needsConfirmation(create.error) && create.variables?.origin === origin
  const machineName = target?.alias ?? "the machine"
  // A web app keeps its first address besides; a port's is on your domain once the name's DNS record is there.
  const note = !hostname ? undefined : service === "web" ? alsoAt(hostname) : <PortDnsRecord hostname={hostname} />

  return (
    <Dialog open onOpenChange={(next) => !next && !create.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>New tunnel</DialogTitle>
        </DialogHeader>
        {privately && settings.privateAddress ? (
          <LinkLive
            title="No tunnel needed"
            endpoint={settings.privateAddress}
            who={`${service === "both" ? "TCP and UDP" : serviceName(service)}, from your machines with pb.`}
            note="On your phone, copy the address from the app."
            onDone={onClose}
          />
        ) : create.data?.preview ? (
          <Starting id={create.data.preview} machineName={machineName} port={port.value} note={note} onDone={onClose} />
        ) : create.data?.tunnel ? (
          <>
            {create.data.domainError && (
              <p role="alert" className="text-sm break-words text-destructive">
                {create.data.tunnel.name} is created, but {hostname} wasn’t added to it.{" "}
                <ErrorMessage error={create.data.domainError} />{" "}
                <Link
                  href={`/tunnels/${encodeURIComponent(create.data.tunnel.id)}`}
                  onClick={onClose}
                  className="text-foreground underline underline-offset-4"
                >
                  Add it on the tunnel’s page
                </Link>
              </p>
            )}
            <Connecting
              created={create.data.tunnel}
              machineName={machineName}
              port={port.value}
              service={service}
              note={create.data.domainError ? undefined : note}
              onDone={onClose}
            />
          </>
        ) : (
          <form
            className="flex min-w-0 flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              if (settings.full ? !settings.privateAddress : settings.off || create.isPending) return
              if (settings.full && port.value) return setPrivately(true)
              if (settings.complete) return create.mutate({ origin, acknowledge: confirming })
              // Say what is missing, and put the cursor there.
              const form = event.currentTarget
              flushSync(() => settings.setTried(true))
              form.querySelector<HTMLElement>("[aria-invalid=true]")?.focus()
            }}
          >
            <LinkSettings settings={settings} />
            {isLimitReached(create.error) ? (
              <LimitReached error={create.error} />
            ) : (
              create.isError && (
                <p className="text-sm text-destructive">
                  {needsConfirmation(create.error) ? create.error.message : <ErrorMessage error={create.error} />}
                </p>
              )
            )}
            <DialogFooter>
              {settings.full ? (
                <MorePorts>
                  <Button type="submit" size="lg" disabled={!settings.privateAddress}>
                    Use privately
                  </Button>
                </MorePorts>
              ) : (
                <>
                  <Button type="button" variant="secondary" size="lg" onClick={onClose} disabled={create.isPending}>
                    Cancel
                  </Button>
                  <Button type="submit" size="lg" disabled={settings.off || create.isPending}>
                    {create.isPending ? "Creating…" : confirming ? "Share anyway" : "Create tunnel"}
                  </Button>
                </>
              )}
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}

/** Binds the hostname to the new tunnel's route, or to both of a TCP and UDP one; the error when that fails, since the tunnel stays either way. */
async function addOwnAddress(queryClient: QueryClient, tunnel: string, hostname: string) {
  try {
    const routes = await queryClient.fetchQuery(routesQuery(tunnel))
    if (!routes.length) throw new Error("The tunnel’s route isn’t there yet.")
    for (const route of routes) await addDomain(tunnel, hostname, route.id)
    await queryClient.invalidateQueries({ queryKey: tunnelQuery(tunnel).queryKey })
  } catch (error) {
    return error
  }
}

/** Follows a new tunnel until its machine has connected it, then shows the address. */
function Connecting({
  created,
  machineName,
  port,
  service,
  note,
  onDone,
}: {
  created: Tunnel
  machineName: string
  port: number
  service: Service
  note?: React.ReactNode
  onDone: () => void
}) {
  // eslint-disable-next-line no-restricted-syntax -- this dialog opens on a click, never in a server render
  const startedAt = useState(() => Date.now())[0]
  const now = useNow(1_000)
  const connecting = (tunnel: Tunnel) => ["pending", "route_unavailable"].includes(tunnel.summary_code)
  const query = useApiQuery({
    ...tunnelQuery(created.id),
    refetchInterval: ({ state }) => (state.data && !connecting(state.data) ? false : 1_000),
  })
  const tunnel = query.data ?? created

  if (connecting(tunnel)) {
    return (
      <div className="flex flex-col items-center gap-3 py-8 text-center">
        <CircleNotchIcon className="size-6 animate-spin text-muted-foreground" />
        <p role="status" className="text-sm text-muted-foreground">
          {now - startedAt > 30_000
            ? `${tunnel.name} is created. Still waiting for ${machineName} to connect it…`
            : `Connecting ${tunnel.name} to ${machineName}…`}
        </p>
        {now - startedAt > 30_000 && (
          <Button variant="secondary" size="lg" onClick={onDone}>
            Close
          </Button>
        )}
      </div>
    )
  }
  if (!tunnel.stable_endpoint) {
    return (
      <div className="flex flex-col items-center gap-3 py-4 text-center">
        <p className="font-medium">{tunnel.name} is created</p>
        <p className="text-sm text-muted-foreground">{note ?? "It gets its address once you add a domain on its page."}</p>
        <Button variant="secondary" size="lg" className="mt-1" onClick={onDone}>
          Done
        </Button>
      </div>
    )
  }
  const waiting =
    tunnel.summary_code === "origin_unreachable"
      ? `Nothing answers on ${service === "web" ? "" : `${serviceName(service)} `}port ${port} on ${machineName} yet. Start it, then try the address.`
      : undefined
  if (service !== "web") return <PortLive tunnel={tunnel} note={note} waiting={waiting} onDone={onDone} />
  return (
    <LinkLive
      title={`${tunnel.name} is live`}
      endpoint={tunnel.stable_endpoint}
      who={whoCanOpen(tunnel)}
      note={note}
      waiting={waiting}
      onDone={onDone}
    />
  )
}
