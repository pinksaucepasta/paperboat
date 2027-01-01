"use client"

import { CircleNotchIcon, WarningCircleIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient, type QueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { flushSync } from "react-dom"
import { ApiError, useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import {
  addDomain,
  connectingPoll,
  createTemporary,
  createTunnel,
  isTunnelEnded,
  routesQuery,
  tunnelQuery,
  type Tunnel,
} from "@/lib/tunnels"
import { queryKeys } from "@/lib/query-keys"
import { webScheme } from "@/lib/service-commands"
import type { Service as PublishedService } from "@/lib/services"
import { useTrack } from "@/lib/analytics"
import { useNow } from "@/lib/use-now"
import { alsoAt, LinkSettings, madeUpName, useLinkSettings } from "@/components/tunnels/link-settings"
import { LinkLive } from "@/components/tunnels/link-live"
import { Starting } from "@/components/tunnels/starting"
import {
  MorePorts,
  needsConfirmation,
  PortLive,
  PrivatePort,
  ServiceChoice,
  serviceName,
  useFullPlan,
  type Service,
} from "@/components/tunnels/port-service"
import { isLimitReached, LimitReached } from "@/components/limit-reached"
import { DomainsLink } from "@/components/domains/domains-link"
import { ErrorMessage } from "@/components/error-reference"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { whoCanOpen } from "@/components/tunnels/free-browser-gate"
import { CertificateFirst } from "@/components/tunnels/trust-certificate"
import { tunnelState } from "@/components/tunnels/tunnel-status"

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
 * signed request), and an address on your domain is added to it. It opens on `service`, an app or device of `machine`.
 */
export function NewTunnelDialog({
  machine,
  service: from,
  onClose,
}: {
  machine?: Machine
  service?: PublishedService
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const settings = useLinkSettings(machine, from)
  const { published, temporary, target, port, service, access, hours, subdomain, hostname } = settings

  // The plan has no public ports at all, and none of what a tunnel asks is needed.
  const none = useFullPlan(service) === 0
  const track = useTrack()
  const create = useMutation({
    mutationFn: async (sent: { origin: string; acknowledge: boolean }) => {
      const wanted = {
        machineId: target!.id,
        workspace: workspace?.id ?? "personal",
        port: port.value,
        access,
        hours,
        service: published?.id,
      }
      const webOrigin = published ? webScheme(port.value) : "http"
      if (temporary) return { temporary: await createTemporary({ ...wanted, scheme: webOrigin, hostname }) }
      const tunnel = await createNamed({
        ...wanted,
        name: madeUpName(published?.name ?? target!.alias, port.value, subdomain || hostname),
        subdomain,
        scheme: service === "web" ? webOrigin : service === "both" ? "tcp" : service,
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
      track("tunnel_created", { workspace_kind, access, temporary, own_address: Boolean(hostname) })
      // Stale at once: only a read says everything its page shows, such as access_choices.
      if (tunnel) queryClient.setQueryData(tunnelQuery(tunnel.id).queryKey, tunnel, { updatedAt: 0 })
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
  const machineName = published?.name ?? target?.alias ?? "the machine"
  const note = hostname ? alsoAt(hostname) : undefined
  // Shared over HTTPS, a device mostly shows a certificate it made itself.
  const ownCertificate = Boolean(published) && service === "web" && webScheme(port.value) === "https"

  return (
    <Dialog open onOpenChange={(next) => !next && !create.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>New tunnel</DialogTitle>
        </DialogHeader>
        {none ? (
          <>
            <ServiceChoice value={service} onChange={settings.setWeb} privately />
            {!published && (
              <PrivatePort machine={target} setMachine={settings.setMachine} mine={settings.mine} port={port} />
            )}
            <DialogFooter>
              <Button variant="secondary" size="lg" onClick={onClose}>
                Done
              </Button>
            </DialogFooter>
          </>
        ) : create.data?.temporary ? (
          <Starting
            id={create.data.temporary}
            machineName={machineName}
            port={port.value}
            ownCertificate={ownCertificate}
            note={note}
            onDone={onClose}
          />
        ) : create.data?.tunnel ? (
          <>
            {create.data.domainError && (
              <p role="alert" className="text-sm break-words text-destructive" data-sentence>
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
              ownCertificate={ownCertificate}
              note={create.data.domainError ? undefined : note}
              onDone={onClose}
            />
          </>
        ) : (
          <form
            className="flex min-w-0 flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              if (settings.off || create.isPending) return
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
                  <DomainsLink error={create.error} onClick={onClose} />
                </p>
              )
            )}
            <DialogFooter>
              {settings.full ? (
                <MorePorts />
              ) : (
                <>
                  <Button type="button" variant="outline" size="lg" onClick={onClose} disabled={create.isPending}>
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

/** Binds the hostname to the new tunnel's route; the error when that fails, since the tunnel stays either way. */
async function addOwnAddress(queryClient: QueryClient, tunnel: string, hostname: string) {
  try {
    const [route] = await queryClient.fetchQuery(routesQuery(tunnel))
    if (!route) throw new Error("The tunnel’s route isn’t there yet.")
    await addDomain(tunnel, hostname, route.id)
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
  ownCertificate,
  note,
  onDone,
}: {
  created: Tunnel
  machineName: string
  port: number
  service: Service
  /** It may show a certificate that its owner has to trust first. */
  ownCertificate: boolean
  note?: string
  onDone: () => void
}) {
  // eslint-disable-next-line no-restricted-syntax -- this dialog opens on a click, never in a server render
  const startedAt = useState(() => Date.now())[0]
  const now = useNow(1_000)
  const connecting = (tunnel: Tunnel) =>
    ["pending", "connector_offline", "route_unavailable"].includes(tunnel.summary_code)
  const query = useApiQuery({
    ...tunnelQuery(created.id),
    refetchInterval: ({ state }) => connectingPoll(state.data),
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
  if (isTunnelEnded(tunnel) || tunnel.paused_by_plan || tunnel.desired_state === "paused") {
    return (
      <div className="flex flex-col items-center gap-3 py-4 text-center">
        <WarningCircleIcon weight="fill" className="size-10 text-destructive" />
        <p className="font-medium">{tunnel.name}</p>
        <p role="status" className="text-sm text-muted-foreground">
          {tunnelState(tunnel).label}
        </p>
        <Button variant="secondary" size="lg" className="mt-1" onClick={onDone}>
          Close
        </Button>
      </div>
    )
  }
  if (!tunnel.stable_endpoint) {
    return (
      <div className="flex flex-col items-center gap-3 py-4 text-center">
        <p className="font-medium">{tunnel.name} is created</p>
        <p role="status" className="text-sm text-muted-foreground">
          {service === "web"
            ? (note ?? "It gets its address once you add a domain on its page.")
            : "The tunnel’s address appears here and on its page once it is ready."}
        </p>
        <Button variant="secondary" size="lg" className="mt-1" onClick={onDone}>
          Done
        </Button>
      </div>
    )
  }
  const waiting =
    tunnel.summary_code === "origin_unreachable" || tunnel.summary_code === "origin_unavailable"
      ? `Nothing answers on ${service === "web" ? "" : `${serviceName(service)} `}port ${port} on ${machineName} yet. Start it, then try the address.`
      : undefined
  if (service !== "web") return <PortLive tunnel={tunnel} waiting={waiting} onDone={onDone} />
  return (
    <CertificateFirst id={tunnel.id} name={machineName} ask={ownCertificate} onDone={onDone}>
      <LinkLive
        title={`${tunnel.name} is live`}
        endpoint={tunnel.stable_endpoint}
        who={whoCanOpen(tunnel)}
        note={note}
        waiting={waiting}
        onDone={onDone}
      />
    </CertificateFirst>
  )
}
