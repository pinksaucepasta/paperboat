"use client"

import { useMutation } from "@tanstack/react-query"
import { useState } from "react"
import { toast } from "sonner"
import { updating, validNodeId, validRegionId, type Selfhost, type Server, type ServerStatus } from "@/lib/selfhost"
import { CopyRow } from "@/components/copy-button"
import { ErrorMessage } from "@/components/error-reference"
import { PanelSection } from "@/components/panel-section"
import { ServerPortsSection } from "@/components/selfhost/server-ports"
import { ServerRuns } from "@/components/selfhost/server-runs"
import { StatusDot, WithDot } from "@/components/status-dot"
import { HoverTip } from "@/components/hover-tip"
import { Button } from "@/components/button"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/input-group"
import { SheetHeader, SheetTitle } from "@/components/sheet"
import { cleanInput } from "@/lib/lowercase"

/** One server, opened from its row: what it runs, its ports, version, name and ID, and Remove. */
export function ServerPanel({
  source,
  server,
  servers,
  status,
  actions,
  load,
  share,
  remove,
}: {
  source: Selfhost
  server: Server
  servers: Server[]
  status: ServerStatus
  /** The app's own actions, beside the close button. */
  actions?: React.ReactNode
  /** The app's own sections under what the server runs: how loaded it is. */
  load?: React.ReactNode
  /** The app's own section above Remove. */
  share?: React.ReactNode
  /** The app's Remove section. */
  remove?: React.ReactNode
}) {
  return (
    <>
      <SheetHeader className="gap-1 border-b border-divider p-6 pt-5">
        {/* Left of the sheet's close button: same top and size, 8 px apart. First, so opening the panel focuses it. */}
        {actions && <div className="absolute top-4 right-14">{actions}</div>}
        {/* The margin keeps a long name out from under the buttons. */}
        <div className={`flex min-w-0 text-base ${actions ? "mr-18" : "mr-8"}`}>
          <WithDot
            capitals
            dot={
              <HoverTip
                label={status.label}
                content={<StatusDot online={status.ok} warn={status.warn} bad={status.bad} />}
              />
            }
          >
            <SheetTitle className="pr-0 text-base">{server.name}</SheetTitle>
          </WithDot>
        </div>
        {!status.ok && <p className="text-sm text-muted-foreground">{status.detail ?? status.label}</p>}
      </SheetHeader>
      <div className="flex flex-col gap-8 overflow-y-auto p-6 text-sm">
        <PanelSection title="Address">
          <CopyRow value={server.address} className="h-9 surface px-3.5 font-mono text-code" />
        </PanelSection>
        <ServerRuns source={source} server={server} servers={servers} />
        {load}
        <ServerPortsSection source={source} server={server} />
        <Version source={source} server={server} />
        {source.manage && <Labels source={source} server={server} />}
        {source.manage && share}
        {source.manage && remove && <PanelSection title="Remove">{remove}</PanelSection>}
      </div>
    </>
  )
}

function Version({ source, server }: { source: Selfhost; server: Server }) {
  const update = useMutation({ mutationFn: () => source.update(server), onSuccess: source.refresh })
  if (!server.version) return null
  return (
    <PanelSection title="Version">
      <div className="flex min-h-8 items-center justify-between gap-4">
        <p className="text-muted-foreground">
          <span className="font-mono text-code">{server.version}</span>
          {!server.update_available && ", the newest"}
        </p>
        {source.manage && server.update_available && !updating(server) && (
          <Button variant="outline" size="lg" disabled={update.isPending} onClick={() => update.mutate()}>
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

/** The server's name can change at any time; its ID is fixed because it forms the node's address. */
function Labels({ source, server }: { source: Selfhost; server: Server }) {
  const [name, setName] = useState(server.name)
  const changed = name.trim() !== server.name
  const save = useMutation({
    mutationFn: () => source.change(server, { name: name.trim() }),
    onSuccess: async () => {
      await source.refresh()
      toast.success("Saved")
    },
  })
  return (
    <PanelSection title="Name and ID">
      <form
        className="flex flex-col gap-3"
        onSubmit={(event) => {
          event.preventDefault()
          if (changed && name.trim() && !save.isPending) save.mutate()
        }}
      >
        <div className="grid grid-cols-2 gap-3">
          <Field className="gap-1.5">
            <FieldLabel htmlFor="server-name">Name</FieldLabel>
            <Input
              id="server-name"
              placeholder="Frankfurt"
              maxLength={80}
              value={name}
              onChange={(event) => {
                save.reset()
                setName(event.target.value)
              }}
              autoComplete="off"
              spellCheck={false}
            />
          </Field>
          <Field className="gap-1.5">
            <FieldLabel>ID</FieldLabel>
            <p className="flex h-9 items-center font-mono text-code text-muted-foreground">{server.id}</p>
          </Field>
        </div>
        <p className="text-xs text-muted-foreground">
          Fixed once the node exists (used at <span className="font-mono text-code">{server.address}</span>).
        </p>
        {save.isError && (
          <p className="text-destructive">
            <ErrorMessage error={save.error} />
          </p>
        )}
        {changed && (
          <Button type="submit" size="lg" className="self-end" disabled={!name.trim() || save.isPending}>
            {save.isPending ? "Saving…" : "Save"}
          </Button>
        )}
      </form>
    </PanelSection>
  )
}

/** A server's name and its ID side by side, as they are typed. With prefix only the node ID is typed, behind the region part. */
export function ServerLabelFields({
  name,
  id,
  prefix,
  onName,
  onId,
}: {
  name: string
  id: string
  prefix?: string
  onName: (value: string) => void
  onId: (value: string) => void
}) {
  const wrong = id !== "" && !(prefix ? validNodeId(prefix, id) : validRegionId(id))
  const input = {
    id: "server-id",
    className: "font-mono",
    maxLength: 40,
    value: id,
    onChange: (event: React.ChangeEvent<HTMLInputElement>) => onId(cleanInput(event.target)),
    autoComplete: "off",
    autoCapitalize: "none",
    spellCheck: false,
    "aria-invalid": wrong || undefined,
  }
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
          <FieldLabel htmlFor="server-id">{prefix ? "Node ID" : "ID"}</FieldLabel>
          {prefix ? (
            <InputGroup>
              <InputGroupAddon className="font-mono">{prefix}-</InputGroupAddon>
              <InputGroupInput {...input} className="pl-0 font-mono" />
            </InputGroup>
          ) : (
            <Input {...input} />
          )}
        </Field>
      </div>
      {wrong && (
        <FieldError>
          {!prefix
            ? "Lowercase letters, digits and dashes. It starts with a letter and doesn’t end with a dash."
            : id === prefix || id.startsWith(`${prefix}-`)
              ? `The address begins with “${prefix}-” already. Type only the node ID.`
              : "Lowercase letters, digits and dashes, no dash at either end. At most 40 characters with the region."}
        </FieldError>
      )}
    </div>
  )
}
