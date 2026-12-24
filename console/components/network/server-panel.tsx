"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { toast } from "sonner"
import { managesWorkspace, type Workspace } from "@/lib/api"
import {
  changeServer,
  refreshNetwork,
  removeServer,
  scopeOf,
  updateServer,
  updating,
  validRegionId,
  type Server,
} from "@/lib/network"
import { useNow } from "@/lib/use-now"
import { CommandBlock } from "@/components/command-block"
import { CopyRow } from "@/components/copy-button"
import { ErrorMessage } from "@/components/error-reference"
import { ConfirmAction } from "@/components/list-toolbar"
import { StatusDot } from "@/components/status-dot"
import { NodeShare } from "@/components/network/node-sharing"
import { ServerPortsSection } from "@/components/network/server-ports"
import { ServerRuns, useOutage } from "@/components/network/server-runs"
import { serverState } from "@/components/network/server-table"
import { PanelSection } from "@/components/services/panel-section"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { SheetHeader, SheetTitle } from "@/components/ui/sheet"

/** One of your servers, opened from its row: what it runs, its ports, version, name and ID, and Remove. */
export function ServerPanel({
  server,
  servers,
  workspace,
  onRemoved,
}: {
  server: Server
  servers: Server[]
  workspace: Workspace | undefined
  onRemoved: (name: string) => void
}) {
  const queryClient = useQueryClient()
  const manage = managesWorkspace(workspace)
  const scope = scopeOf(workspace)
  const state = serverState(server, useNow())
  const outage = useOutage(server, servers, workspace)
  const [removing, setRemoving] = useState(false)
  const lost = [outage("tunnels"), outage("relay")].filter(Boolean).join(" ")
  return (
    <>
      <SheetHeader className="gap-1 border-b border-divider p-6 pr-14">
        <SheetTitle className="truncate text-base">{server.name}</SheetTitle>
        <p className="flex items-center gap-2 text-sm text-muted-foreground">
          <StatusDot online={state.ok} warn={state.warn} />
          {state.label}
        </p>
        {state.detail && <p className="text-sm text-muted-foreground">{state.detail}</p>}
      </SheetHeader>
      <div className="flex flex-col gap-8 overflow-y-auto p-6 text-sm">
        <PanelSection title="Address">
          <CopyRow value={server.address} className="h-9 surface px-3.5 font-mono text-code" />
        </PanelSection>
        <ServerRuns server={server} servers={servers} workspace={workspace} />
        <ServerPortsSection scope={scope} server={server} manage={manage} />
        <Version scope={scope} server={server} manage={manage} />
        {manage && <Labels scope={scope} server={server} />}
        {manage && <NodeShare scope={scope} server={server} />}
        {manage && (
          <PanelSection title="Remove">
            <div className="flex items-center justify-between gap-4">
              <p className="text-muted-foreground">Takes it out of this workspace now.</p>
              <Button variant="destructive" size="lg" onClick={() => setRemoving(true)}>
                Remove node
              </Button>
            </div>
          </PanelSection>
        )}
      </div>
      <ConfirmAction
        open={removing}
        onOpenChange={setRemoving}
        title={`Remove ${server.name}?`}
        description={`${lost ? `${lost} ` : ""}It leaves this account only.`}
        action="Remove node"
        pending="Removing…"
        confirmName={server.name}
        mutation={{
          mutationFn: () => removeServer(scope, server),
          onSuccess: async () => {
            await refreshNetwork(queryClient)
            onRemoved(server.name)
          },
        }}
      />
    </>
  )
}

/** After Remove: what deletes Paperboat from the server itself, kept on screen until closed. */
export function RemovedServerDialog({ name, onClose }: { name: string; onClose: () => void }) {
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogTitle>{name} removed</DialogTitle>
        <p className="text-sm text-muted-foreground">pbh stays on the machine until someone runs this there:</p>
        <CommandBlock command="sudo pbh uninstall --remove-data" />
      </DialogContent>
    </Dialog>
  )
}

function Version({ scope, server, manage }: { scope: ReturnType<typeof scopeOf>; server: Server; manage: boolean }) {
  const queryClient = useQueryClient()
  const update = useMutation({ mutationFn: () => updateServer(scope, server), onSuccess: () => refreshNetwork(queryClient) })
  if (!server.version) return null
  return (
    <PanelSection title="Version">
      <div className="flex min-h-8 items-center justify-between gap-4">
        <p className="text-muted-foreground">
          <span className="font-mono text-code">{server.version}</span>
          {!server.update_available && ", the newest"}
        </p>
        {manage && server.update_available && !updating(server) && (
          <Button variant="secondary" size="lg" disabled={update.isPending} onClick={() => update.mutate()}>
            Update to {server.update_available}
          </Button>
        )}
      </div>
      {update.isError && (
        <p className="text-destructive">
          <ErrorMessage error={update.error} />
        </p>
      )}
    </PanelSection>
  )
}

/** The server's name and ID. No address carries the ID, so both can change at any time. */
function Labels({ scope, server }: { scope: ReturnType<typeof scopeOf>; server: Server }) {
  const queryClient = useQueryClient()
  const [name, setName] = useState(server.name)
  const [id, setId] = useState(server.id)
  const wrong = !validRegionId(id)
  const changed = name.trim() !== server.name || id !== server.id
  const save = useMutation({
    mutationFn: () => changeServer(scope, server, { name: name.trim(), id }),
    onSuccess: async () => {
      await refreshNetwork(queryClient)
      toast.success("Saved")
    },
  })
  return (
    <PanelSection title="Name and ID">
      <form
        className="flex flex-col gap-3"
        onSubmit={(event) => {
          event.preventDefault()
          if (changed && !wrong && name.trim() && !save.isPending) save.mutate()
        }}
      >
        <ServerLabelFields
          name={name}
          id={id}
          onName={(value) => {
            save.reset()
            setName(value)
          }}
          onId={(value) => {
            save.reset()
            setId(value)
          }}
        />
        {save.isError && (
          <p className="text-destructive">
            <ErrorMessage error={save.error} />
          </p>
        )}
        {changed && (
          <Button type="submit" size="lg" className="self-end" disabled={wrong || !name.trim() || save.isPending}>
            {save.isPending ? "Saving…" : "Save"}
          </Button>
        )}
      </form>
    </PanelSection>
  )
}

/** A server's name and its ID side by side, as they are typed. */
export function ServerLabelFields({
  name,
  id,
  onName,
  onId,
}: {
  name: string
  id: string
  onName: (value: string) => void
  onId: (value: string) => void
}) {
  const wrong = id !== "" && !validRegionId(id)
  return (
    <div className="flex flex-col gap-1.5">
      <div className="grid grid-cols-2 gap-3">
        <Field className="gap-1.5">
          <FieldLabel htmlFor="server-name">Name</FieldLabel>
          <Input
            id="server-name"
            placeholder="Frankfurt"
            maxLength={80}
            value={name}
            onChange={(event) => onName(event.target.value)}
            autoComplete="off"
            spellCheck={false}
          />
        </Field>
        <Field className="gap-1.5" data-invalid={wrong || undefined}>
          <FieldLabel htmlFor="server-id">ID</FieldLabel>
          <Input
            id="server-id"
            className="font-mono"
            maxLength={40}
            value={id}
            onChange={(event) => onId(event.target.value.toLowerCase())}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            aria-invalid={wrong || undefined}
          />
        </Field>
      </div>
      {wrong && (
        <p className="text-xs text-muted-foreground">
          Lowercase letters, digits and dashes. The ID starts with a letter.
        </p>
      )}
    </div>
  )
}
