"use client"

import { CircleNotchIcon, PlusIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { meQuery, useApiQuery, useMachines, useWorkspace, type Machine } from "@/lib/api"
import { createTunnel, tunnelQuery, type Tunnel } from "@/lib/tunnels"
import { useTrack } from "@/lib/analytics"
import { useNow } from "@/lib/use-now"
import { canPreview, MachineChoice, usePort } from "@/components/tunnels/machine-choice"
import { LinkLive } from "@/components/tunnels/link-live"
import { needsConfirmation, ServiceChoice, UdpLive, type Service } from "@/components/tunnels/udp"
import { isLimitReached, LimitReached } from "@/components/limit-reached"
import { ErrorMessage } from "@/components/error-reference"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { AudienceChoice, useBrowserGated, whoCanOpen, type Mode } from "@/components/tunnels/free-browser-gate"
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
 * Pick a machine, a port and a name; the machine creates the tunnel itself (the control plane accepts only its signed
 * request), and the dialog hands you the address. Hostnames and your own domains are added on the tunnel's page.
 */
export function NewTunnelDialog({ machine, onClose }: { machine?: Machine; onClose: () => void }) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const gated = useBrowserGated()
  const me = useApiQuery(meQuery).data
  const machines = useMachines(true)
  // The machine signs in its owner's name, so only they can have it create a tunnel.
  const mine = (candidate: Machine) => candidate.owner_account === me?.id
  const usable = (candidate: Machine) => mine(candidate) && canPreview(candidate)
  const [chosen, setChosen] = useShellState<Machine | undefined>("tunnels/new-tunnel.tsx:chosen", machine)
  const target = chosen ?? machines.data?.find(usable)
  const [name, setName] = useShellState("tunnels/new-tunnel.tsx:name", "")
  const tunnelName = name.replace(/-+$/, "")
  const port = usePort()
  const [service, setService] = useShellState<Service>("tunnels/new-tunnel.tsx:service", "web")
  const udp = service === "udp"
  const [chosenAccess, setAccess] = useShellState<Mode | undefined>("tunnels/new-tunnel.tsx:access", undefined)
  const defaultAccess = workspace?.default_access.tunnels ?? "private"
  const access = udp ? "public" : (chosenAccess ?? defaultAccess)

  // Why Create is off when it is about the machine; a wrong port shows on its field.
  const problem =
    !machines.data || !me
      ? undefined
      : !target
        ? machines.data.length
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
    mutationFn: (sent: { origin: string; acknowledge: boolean }) =>
      createTunnel({
        machineId: target!.id,
        workspace: workspace?.id ?? "personal",
        name: tunnelName,
        port: port.value,
        access,
        udp,
        acknowledge: sent.acknowledge,
      }),
    onSuccess: (tunnel) => {
      track("tunnel_created", { workspace_kind: workspace?.kind ?? "personal", access })
      queryClient.setQueryData(tunnelQuery(tunnel.id).queryKey, tunnel)
    },
    // Also after an error: a machine that stopped answering may have created it.
    onSettled: () => queryClient.invalidateQueries({ queryKey: ["tunnels"] }),
  })
  const origin = `${service}:${port.value}`
  // The yes is for the service the warning was about, not for one typed since.
  const confirming = needsConfirmation(create.error) && create.variables?.origin === origin
  const ready = Boolean(workspace && target && usable(target) && tunnelName && port.value)

  return (
    <Dialog open onOpenChange={(next) => !next && !create.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>New tunnel</DialogTitle>
        </DialogHeader>
        {create.data ? (
          <Connecting
            created={create.data}
            machineName={target?.alias ?? "the machine"}
            port={port.value}
            udp={udp}
            onDone={onClose}
          />
        ) : (
          <form
            className="flex min-w-0 flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              if (ready) create.mutate({ origin, acknowledge: confirming })
            }}
          >
            <Field className="gap-1.5">
              <FieldLabel htmlFor="tunnel-name">Name</FieldLabel>
              <Input
                id="tunnel-name"
                autoFocus
                placeholder="my-app"
                value={name}
                onChange={(event) => setName(slug(event.target.value))}
                autoComplete="off"
                spellCheck={false}
              />
            </Field>
            <ServiceChoice value={service} onChange={setService} />
            <div className="grid grid-cols-[minmax(0,1fr)_6rem] gap-3">
              <Field className="min-w-0 gap-1.5">
                <FieldLabel>Machine</FieldLabel>
                <MachineChoice
                  value={target}
                  onChange={setChosen}
                  usable={usable}
                  why={(candidate) => (mine(candidate) ? undefined : "Not yours")}
                />
              </Field>
              <Field className="gap-1.5">
                <FieldLabel htmlFor="tunnel-port">Port</FieldLabel>
                <Input
                  id="tunnel-port"
                  inputMode="numeric"
                  value={port.text}
                  onChange={(event) => port.set(event.target.value)}
                  aria-invalid={port.text !== "" && !port.value}
                  className="font-mono"
                />
              </Field>
            </div>
            {problem && <p className="text-sm text-muted-foreground">{problem}</p>}
            {!udp && (
              <div className="text-sm">
                <AudienceChoice
                  name="new-tunnel"
                  value={access}
                  gated={gated}
                  onChange={setAccess}
                  team={defaultAccess === "team"}
                />
              </div>
            )}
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

/** Follows a new tunnel until its machine has connected it, then shows the address. */
function Connecting({
  created,
  machineName,
  port,
  udp,
  onDone,
}: {
  created: Tunnel
  machineName: string
  port: number
  udp: boolean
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
        <p className="text-sm text-muted-foreground">It gets its address once you add a domain on its page.</p>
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
      waiting={
        tunnel.summary_code === "origin_unreachable"
          ? `Nothing answers on port ${port} on ${machineName} yet. Start your app and reload.`
          : undefined
      }
      onDone={onDone}
    />
  )
}
