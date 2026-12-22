"use client"

import { CircleNotchIcon, PlusIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient, type QueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { meQuery, useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { addDomain, createTunnel, routesQuery, tunnelQuery, type Tunnel } from "@/lib/tunnels"
import { useTrack } from "@/lib/analytics"
import { useNow } from "@/lib/use-now"
import { alsoAt, LinkSettings, useLinkSettings } from "@/components/tunnels/link-settings"
import { canPreview } from "@/components/tunnels/machine-choice"
import { LinkLive } from "@/components/tunnels/link-live"
import { needsConfirmation, ServiceChoice, UdpLive, type Service } from "@/components/tunnels/udp"
import { isLimitReached, LimitReached } from "@/components/limit-reached"
import { ErrorMessage } from "@/components/error-reference"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { whoCanOpen } from "@/components/tunnels/free-browser-gate"
import { useShellState } from "@/lib/use-shell-state"

/** A tunnel name is kept to lowercase letters, digits and dashes, so it reads well in its address. */
const slug = (value: string) =>
  value
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, "-")
    .replace(/^-+/, "")
    .slice(0, 63)

/** Asks to open the dialog, which TunnelList mounts beside the page (see there). */
export function NewTunnelButton({ onOpen }: { onOpen: () => void }) {
  return (
    <Button size="lg" onClick={onOpen}>
      <PlusIcon data-icon="inline-start" />
      New tunnel
    </Button>
  )
}

/**
 * The settings a preview has too, then the tunnel's name and kind; the machine creates the tunnel itself (the control
 * plane accepts only its signed request), an address on your domain is added to it, and the dialog hands you the address.
 */
export function NewTunnelDialog({ machine, onClose }: { machine?: Machine; onClose: () => void }) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const me = useApiQuery(meQuery).data
  // The machine signs in its owner's name, so only they can have it create a tunnel.
  const mine = (candidate: Machine) => candidate.owner_account === me?.id
  const usable = (candidate: Machine) => mine(candidate) && canPreview(candidate)
  const settings = useLinkSettings("tunnel", usable, machine)
  const { machines, target, port, hours } = settings
  const [name, setName] = useShellState("tunnels/new-tunnel.tsx:name", "")
  const tunnelName = name.replace(/-+$/, "")
  const [service, setService] = useShellState<Service>("tunnels/new-tunnel.tsx:service", "web")
  const udp = service === "udp"
  const access = udp ? "public" : settings.access
  const hostname = settings.own && !udp ? settings.hostname : undefined

  // Why Create is off when it is about the machine; a wrong port shows on its field.
  const problem =
    !machines || !me
      ? undefined
      : !target
        ? machines.length
          ? "None of your own machines can create a tunnel right now. Bring one online first."
          : "Add a machine first. The tunnel leads to it."
        : !mine(target)
          ? `${target.alias} isn’t your machine. Only its owner can create tunnels on it.`
          : !target.online
            ? `${target.alias} is offline. Bring it online or choose another machine.`
            : canPreview(target)
              ? undefined
              : `Previews and tunnels are off on ${target.alias}.`

  const track = useTrack()
  const create = useMutation({
    mutationFn: async (sent: { origin: string; acknowledge: boolean }) => {
      const tunnel = await createTunnel({
        machineId: target!.id,
        workspace: workspace?.id ?? "personal",
        name: tunnelName,
        port: port.value,
        access,
        udp,
        hours,
        acknowledge: sent.acknowledge,
      })
      // The tunnel exists from here on: a domain that could not be added is said beside it, not instead of it.
      const domainError = hostname ? await addOwnAddress(queryClient, tunnel.id, hostname) : undefined
      return { tunnel, hostname, domainError }
    },
    onSuccess: ({ tunnel }) => {
      track("tunnel_created", { workspace_kind: workspace?.kind ?? "personal", access })
      queryClient.setQueryData(tunnelQuery(tunnel.id).queryKey, tunnel)
    },
    // Also after an error: a machine that stopped answering may have created it.
    onSettled: () => queryClient.invalidateQueries({ queryKey: ["tunnels"] }),
  })
  const origin = `${service}:${port.value}`
  // The yes is for the service the warning was about, not for one typed since.
  const confirming = needsConfirmation(create.error) && create.variables?.origin === origin
  const ready = Boolean(workspace && target && usable(target) && tunnelName && port.value && (udp || settings.addressReady))

  return (
    <Dialog open onOpenChange={(next) => !next && !create.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>New tunnel</DialogTitle>
        </DialogHeader>
        {create.data ? (
          <>
            {create.data.domainError && (
              <p role="alert" className="text-sm break-words text-destructive">
                {create.data.tunnel.name} is created, but {create.data.hostname} wasn’t added to it.{" "}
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
              machineName={target?.alias ?? "the machine"}
              port={port.value}
              udp={udp}
              note={create.data.hostname && !create.data.domainError ? alsoAt(create.data.hostname) : undefined}
              onDone={onClose}
            />
          </>
        ) : (
          <form
            className="flex min-w-0 flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              if (ready) create.mutate({ origin, acknowledge: confirming })
            }}
          >
            <LinkSettings
              settings={settings}
              usable={usable}
              why={(candidate) => (mine(candidate) ? undefined : "Not yours")}
              problem={problem}
              udp={udp}
            />
            <Field className="gap-1.5">
              <FieldLabel htmlFor="tunnel-name">Name</FieldLabel>
              <Input
                id="tunnel-name"
                placeholder="my-app"
                value={name}
                onChange={(event) => setName(slug(event.target.value))}
                autoComplete="off"
                spellCheck={false}
              />
            </Field>
            <ServiceChoice value={service} onChange={setService} />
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
              <Button type="button" variant="secondary" size="lg" onClick={onClose} disabled={create.isPending}>
                Cancel
              </Button>
              <Button type="submit" size="lg" disabled={!ready || create.isPending}>
                {create.isPending ? "Creating…" : confirming ? "Share anyway" : "Create tunnel"}
              </Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}

/** Binds the hostname to the new tunnel's one route; the error when that fails, since the tunnel stays either way. */
async function addOwnAddress(queryClient: QueryClient, tunnel: string, hostname: string) {
  try {
    const [route] = await queryClient.fetchQuery(routesQuery(tunnel))
    if (!route) throw new Error("The tunnel’s route isn’t there yet.")
    await addDomain(tunnel, hostname, route.id)
  } catch (error) {
    return error
  }
}

/** Follows a new tunnel until its machine has connected it, then shows the address. */
function Connecting({
  created,
  machineName,
  port,
  udp,
  note,
  onDone,
}: {
  created: Tunnel
  machineName: string
  port: number
  udp: boolean
  note?: string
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
  if (udp) {
    return (
      <UdpLive
        tunnel={tunnel}
        waiting={
          tunnel.summary_code === "origin_unreachable"
            ? `Nothing answers on UDP port ${port} on ${machineName} yet. Start your service.`
            : undefined
        }
        onDone={onDone}
      />
    )
  }
  return (
    <LinkLive
      label={tunnel.name}
      endpoint={tunnel.stable_endpoint}
      who={whoCanOpen(tunnel)}
      note={note}
      waiting={
        tunnel.summary_code === "origin_unreachable"
          ? `Nothing answers on port ${port} on ${machineName} yet. Start your app and reload.`
          : undefined
      }
      onDone={onDone}
    />
  )
}
