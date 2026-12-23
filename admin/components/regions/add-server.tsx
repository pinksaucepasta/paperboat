"use client"

import { CheckCircleIcon, CircleNotchIcon } from "@phosphor-icons/react"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { CommandBlock } from "@/components/command-block"
import { ErrorBlock } from "@/components/error-block"
import { TextField } from "@/components/fields"
import type { Region } from "@/components/regions/dialogs"
import type { DialogControl } from "@/components/row-menu"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Skeleton } from "@/components/ui/skeleton"
import { ApiError, operatorAction, useApiQuery, type ActionHeaders, type Data, type Schemas } from "@/lib/api"
import { coreCommand, installCommand, serverLabel, type Server } from "@/lib/servers"

type Added = Schemas["SelfhostInstallation"][]

const code = { type: "text", autoComplete: "off", spellCheck: false, className: "font-mono" } as const

/** The ports the server must answer on; the first closed one is said as what to do about it. */
async function checkPorts(h: ActionHeaders, body: { address: string; code: string }) {
  const { checks } = await operatorAction<Schemas["SelfhostPortChecks"]>("POST", "/v1/admin/selfhost/port-checks", { ...h, key: `${h.key}-ports` }, body)
  const closed = checks.filter((c) => !c.reachable)
  if (closed.length === 0) return
  const ports = closed.filter((c) => c.port > 0).map((c) => `${c.port}/${c.protocol} over ${c.family === "ipv6" ? "IPv6" : "IPv4"}`)
  throw new ApiError(409, "ports_closed", ports.length ? `The server can’t be reached on ${ports.join(", ")}. Open it in the firewall and try again.` : `The server can’t be reached: ${closed[0].detail}.`)
}

/** Add one of our servers to a region: a command to run there, the code it prints, and a wait until it runs. */
export function AddServerDialog({ region, servers, ...control }: { region: Region; servers: Server[] } & DialogControl) {
  const options = useApiQuery<Schemas["SelfhostInstallOptions"]>(["install-options"], "/v1/admin/selfhost/install-options")
  const [city, setCity] = useState("")
  const [address, setAddress] = useState("")
  const [secret, setSecret] = useState("")
  const [added, setAdded] = useState<Added>()
  if (added) return <WaitForServer region={region} added={added} city={city.trim()} {...control} />
  const label = serverLabel(region.id, city, servers)
  const body = { address: address.trim(), code: secret.trim() }
  return (
    <ActionDialog<Added>
      {...control}
      wide
      keepOpen
      title={`Add a server to ${region.display_name}`}
      target={body.address || "server"}
      submitLabel="Add server"
      valid={label !== "" && body.address !== "" && body.code !== ""}
      run={async (h) => {
        await checkPorts(h, body)
        const result = await operatorAction<{ installations: Added }>("POST", "/v1/admin/selfhost/enrollments", h, body)
        // The city can also be set from the server's menu: the server is added either way.
        for (const { node_id } of result.installations) await operatorAction("POST", `/v1/admin/nodes/${encodeURIComponent(node_id)}/site`, { target: node_id, key: `${h.key}-${node_id}`.slice(0, 128) }, { site: city.trim() }).catch(() => {})
        setAdded(result.installations)
        return result.installations
      }}
    >
      <TextField label="City" value={city} onChange={setCity} placeholder="Helsinki" maxLength={60} />
      <div className="flex flex-col gap-2 text-sm">
        <span className="text-xs font-medium">Run this on the new server</span>
        {options.isError ? (
          <ErrorBlock what="the command" error={options.error} retry={() => options.refetch()} />
        ) : !options.data ? (
          <Skeleton className="h-10 w-full" />
        ) : label ? (
          <CommandBlock command={installCommand(options.data, region.id, label)} />
        ) : (
          <p className="rounded-lg bg-muted px-3.5 py-3 text-xs text-muted-foreground">Type the city first.</p>
        )}
        <p className="text-xs text-muted-foreground">As root on Linux, with Docker and a public IPv4 address.</p>
      </div>
      <div className="flex flex-col gap-3 border-t border-divider pt-4">
        <p className="text-xs font-medium">Paste what it printed</p>
        <TextField label="Address" value={address} onChange={setAddress} placeholder="203.0.113.7" {...code} />
        <TextField label="Code" value={secret} onChange={setSecret} hint="The code works once, for 15 minutes." {...code} />
      </div>
    </ActionDialog>
  )
}

function WaitForServer({ region, added, city, open, onOpenChange }: { region: Region; added: Added; city: string } & DialogControl) {
  const ids = added.map((i) => i.installation_id)
  const list = useApiQuery<Data<"/v1/admin/selfhost/installations">>(["added", ...ids], `/v1/admin/selfhost/installations?limit=200&region=${encodeURIComponent(region.id)}`, 3000)
  const running = ids.every((id) => list.data?.installations.some((i) => i.installation_id === id && i.ready))
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{running ? `${city} is running` : "Waiting for the server"}</DialogTitle>
        </DialogHeader>
        <div className="flex items-center gap-3 text-sm" role="status">
          {running ? <CheckCircleIcon weight="fill" className="size-6 shrink-0 text-success" /> : <CircleNotchIcon className="size-5 shrink-0 animate-spin text-muted-foreground" />}
          {running ? `It serves ${region.display_name} now.` : "It is starting. This takes about a minute."}
        </div>
        {!running && (
          <div className="flex flex-col gap-2 border-t border-divider pt-4">
            <p className="text-xs text-muted-foreground">Nothing happens? Run this on the server to check it.</p>
            <CommandBlock command="pbh status" />
          </div>
        )}
        <DialogFooter>
          <Button size="lg" variant={running ? "default" : "outline"} onClick={() => onOpenChange(false)}>
            {running ? "Done" : "Close"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** Add another server of the control plane itself. */
export function AddCoreServerDialog(control: DialogControl) {
  const [region, setRegion] = useState("")
  const [number, setNumber] = useState("1")
  const [host, setHost] = useState("")
  const [secret, setSecret] = useState("")
  const ready = /^[a-z][a-z0-9-]{0,62}$/.test(region) && /^\d{1,2}$/.test(number) && host !== ""
  const address = `${host}:7277`
  return (
    <ActionDialog
      {...control}
      wide
      title="Add a core server"
      target={address}
      submitLabel="Add server"
      valid={ready && secret.trim() !== ""}
      run={(h) => operatorAction("POST", "/v1/admin/server-nodes/enrollments", h, { address, code: secret.trim() })}
    >
      <div className="grid gap-4 sm:grid-cols-2">
        <TextField label="Region" value={region} onChange={(v) => setRegion(v.trim().toLowerCase())} placeholder="helsinki" />
        <TextField label="Number in that region" value={number} onChange={setNumber} inputMode="numeric" />
      </div>
      <TextField label="Its name in the DNS" value={host} onChange={(v) => setHost(v.trim())} placeholder="server-3.example.com" />
      <div className="flex flex-col gap-2 text-sm">
        <span className="text-xs font-medium">Run this on the new server</span>
        {ready ? <CommandBlock command={coreCommand(region, number, host)} /> : <p className="rounded-lg bg-muted px-3.5 py-3 text-xs text-muted-foreground">Fill in the fields above first.</p>}
      </div>
      <TextField label="The code it printed" value={secret} onChange={setSecret} hint="The code works once, for 15 minutes." {...code} />
      <div className="flex flex-col gap-2 text-sm">
        <span className="text-xs font-medium">Once it is added, start it there</span>
        <CommandBlock command="paperboat-server serve --config /etc/paperboat/node.json" />
      </div>
    </ActionDialog>
  )
}
