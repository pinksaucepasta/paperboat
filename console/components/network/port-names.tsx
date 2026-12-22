"use client"

import { PencilSimpleIcon, PlugsIcon, PlusIcon, TrashIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useDeferredValue, useState } from "react"
import { toast } from "sonner"
import { clientConfigQuery, machinesQuery, useApiQuery, useMachine, useWorkspace } from "@/lib/api"
import {
  portNameAddress,
  portNamePattern,
  portNamesQuery,
  removePortName,
  setPortName,
  validPort,
  type PortName,
  type PortNameScope,
} from "@/lib/port-names"
import { CopyText } from "@/components/copy-button"
import { ConfirmAction, ListToolbar } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { MachinePicker } from "@/components/machine-picker"
import { RowMenus, type Entry } from "@/components/row-menus"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { ErrorMessage } from "@/components/error-reference"
import { useLastCount } from "@/lib/last-count"
import { useShellState } from "@/lib/use-shell-state"

const scopeLabels: Record<PortNameScope, string> = {
  machine: "One machine",
  all_machines: "All machines",
  top_level: "Top level",
}

const columns = (
  <>
    <colgroup>
      <col />
      <col className="hidden w-[28%] sm:table-column" />
      <col className="hidden w-20 sm:table-column" />
      <col className="w-12" />
    </colgroup>
    <thead className="border-b border-divider text-left text-xs text-muted-foreground">
      <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
        <th>Address</th>
        <th className="hidden sm:table-cell">Applies to</th>
        <th className="hidden text-right sm:table-cell">Port</th>
        <th aria-label="Actions" />
      </tr>
    </thead>
  </>
)

/** Names for ports, the Network page's first tab: each row is the address it opens in a browser. */
export function PortNames() {
  const workspace = useWorkspace()
  const ws = workspace?.id ?? ""
  const list = useApiQuery({ ...portNamesQuery(ws), enabled: Boolean(workspace) })
  const domain = useApiQuery(clientConfigQuery).data?.local_access_base_domain ?? ""
  const lastRows = useLastCount("network/port-names", list.data?.length)
  const [adding, setAdding] = useShellState("network/port-names.tsx:adding", false)
  // Owners and admins (everyone in a personal workspace) set names that cover more than one machine.
  const wide = workspace?.kind === "personal" || workspace?.role === "owner" || workspace?.role === "admin"

  const [search, setSearch] = useShellState("network/port-names.tsx:search", "")
  const q = useDeferredValue(search.trim().toLowerCase())
  const names = (list.data ?? []).filter(
    (name) => !q || [portNameAddress(name, domain), appliesTo(name), String(name.port)].some((text) => text.toLowerCase().includes(q)),
  )
  const add = (
    <Button size="lg" onClick={() => setAdding(true)}>
      <PlusIcon data-icon="inline-start" />
      Add name
    </Button>
  )

  return (
    <section id="port-names" className="flex flex-col gap-3">
      {list.isError ? (
        <LoadError what="port names" error={list.error} retry={() => list.refetch()} />
      ) : list.isSuccess && list.data.length === 0 ? (
        <Empty className="py-16">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <PlugsIcon />
            </EmptyMedia>
            <EmptyTitle>Open a port by name</EmptyTitle>
            <EmptyDescription>
              Give a port a name and open it in a browser, like {domain ? `jellyfin.${domain}` : "jellyfin"}.
            </EmptyDescription>
          </EmptyHeader>
          <EmptyContent>{add}</EmptyContent>
        </Empty>
      ) : (
        <>
          <ListToolbar search={{ value: search, onChange: setSearch, placeholder: "Search port names" }}>{add}</ListToolbar>
          <table className="w-full table-fixed text-sm">
            {columns}
            <tbody className="divide-y divide-divider border-b border-divider">
              {list.isPending ? (
                <TableRowsSkeleton
                  rows={lastRows || 3}
                  columns={[
                    { bar: "w-48" },
                    { className: "hidden sm:table-cell", bar: "w-28" },
                    { className: "hidden text-right sm:table-cell", bar: "w-10" },
                    { empty: true },
                  ]}
                />
              ) : (
                names.map((name) => <NameRow key={name.id} name={name} domain={domain} wide={wide} />)
              )}
            </tbody>
          </table>
          {list.isSuccess && names.length === 0 && (
            <p className="py-12 text-center text-sm text-muted-foreground">No port names match</p>
          )}
        </>
      )}
      {adding && <AddNameDialog wide={wide} domain={domain} onClose={() => setAdding(false)} />}
    </section>
  )
}

const target = (name: PortName) =>
  name.scope === "all_machines" ? "every machine" : (name.machine_alias ?? "a machine")

const appliesTo = (name: PortName) =>
  name.scope === "all_machines" ? scopeLabels.all_machines : `${scopeLabels[name.scope]} · ${target(name)}`

function NameRow({ name, domain, wide }: { name: PortName; domain: string; wide: boolean }) {
  const workspace = useWorkspace()
  const queryClient = useQueryClient()
  const [removing, setRemoving] = useShellState(`network/port-names.tsx:removing:${name.id}`, false)
  const [editing, setEditing] = useShellState(`network/port-names.tsx:editing:${name.id}`, false)
  const address = portNameAddress(name, domain)
  const machineScoped = name.scope === "machine"
  // Machine names are managed by whoever manages that machine; wide names by owners and admins.
  const machines = useApiQuery({ ...machinesQuery(workspace?.id ?? ""), enabled: machineScoped && !wide && Boolean(workspace) })
  const machine = machines.data?.items.find((entry) => entry.id === name.machine_id)
  const canChange = machineScoped ? wide || machine?.can_manage === true : wide
  const entries: Entry[] = [
    { kind: "item", label: "Change port", icon: PencilSimpleIcon, onSelect: () => setEditing(true) },
    { kind: "item", label: "Remove name", icon: TrashIcon, destructive: true, onSelect: () => setRemoving(true) },
  ]
  const row = (actions?: React.ReactNode) => (
    <tr className="transition-colors hover:bg-surface data-popup-open:bg-surface [&>td]:h-14 [&>td]:px-3">
      <td>
        <div className="flex min-w-0 flex-col items-start">
          <CopyText value={address} className="font-mono text-code font-medium" />
          <span className="max-w-full truncate text-xs text-muted-foreground sm:hidden">
            {appliesTo(name)} · port {name.port}
          </span>
          {name.shadowed && (
            <span className="max-w-full truncate text-xs text-muted-foreground">
              A machine named {name.name} now uses this address.
            </span>
          )}
        </div>
      </td>
      <td className="hidden truncate text-muted-foreground sm:table-cell">{appliesTo(name)}</td>
      <td className="hidden text-right font-mono text-code sm:table-cell">{name.port}</td>
      <td className="text-right">{actions}</td>
    </tr>
  )
  if (!canChange) return row()
  return (
    <RowMenus
      label={`Actions for ${address}`}
      entries={entries}
      row={row}
      dialogs={
        <>
          {editing && <ChangePortDialog name={name} address={address} onClose={() => setEditing(false)} />}
          <ConfirmAction
            open={removing}
            onOpenChange={setRemoving}
            title={`Remove ${address}?`}
            description="The address stops opening this port. The port itself keeps running."
            action="Remove name"
            pending="Removing…"
            mutation={{
              mutationFn: () => removePortName(workspace?.id ?? "", name.id),
              onSuccess: async () => {
                await queryClient.invalidateQueries({ queryKey: ["port-names"] })
                toast.success(`${address} removed`)
              },
            }}
          />
        </>
      }
    />
  )
}

/** A name's port is the one thing to change: saving the same name again points it at the new port. */
function ChangePortDialog({ name, address, onClose }: { name: PortName; address: string; onClose: () => void }) {
  const workspace = useWorkspace()
  const queryClient = useQueryClient()
  const [portText, setPortText] = useState(String(name.port))
  const port = Number(portText)
  const problem = portText && !validPort(port) ? "A port is a number from 1 to 65535." : undefined
  const save = useMutation({
    mutationFn: () =>
      setPortName(workspace?.id ?? "", {
        scope: name.scope,
        name: name.name,
        port,
        ...(name.scope !== "all_machines" && name.machine_id ? { machine_id: name.machine_id } : {}),
      }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ["port-names"] })
      toast.success(`${address} now opens port ${port}`)
      onClose()
    },
  })
  return (
    <Dialog open onOpenChange={(next) => !next && !save.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle className="truncate font-mono text-base">{address}</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (portText && !problem && port !== name.port) save.mutate()
          }}
        >
          <Field data-invalid={Boolean(problem || save.isError)} className="gap-1.5">
            <FieldLabel htmlFor="port-name-edit-port">Port</FieldLabel>
            <Input
              id="port-name-edit-port"
              autoFocus
              inputMode="numeric"
              value={portText}
              onChange={(event) => {
                save.reset()
                setPortText(event.target.value)
              }}
              aria-invalid={Boolean(problem)}
              autoComplete="off"
              className="font-mono"
            />
            {(problem || save.isError) && (
              <FieldError>{problem ?? (save.error ? <ErrorMessage error={save.error} /> : undefined)}</FieldError>
            )}
          </Field>
          <DialogFooter>
            <Button type="button" variant="secondary" size="lg" onClick={onClose} disabled={save.isPending}>
              Cancel
            </Button>
            <Button
              type="submit"
              size="lg"
              disabled={!portText || Boolean(problem) || port === name.port || save.isPending}
            >
              {save.isPending ? "Saving…" : "Save"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function AddNameDialog({ wide, domain, onClose }: { wide: boolean; domain: string; onClose: () => void }) {
  const workspace = useWorkspace()
  const queryClient = useQueryClient()
  const [scope, setScope] = useShellState<PortNameScope>("network/port-names.tsx:scope", "machine")
  const [draft, setDraft] = useShellState("network/port-names.tsx:draft", "")
  const [portText, setPortText] = useShellState("network/port-names.tsx:portText", "")
  const [machineId, setMachineId] = useShellState<string | null>("network/port-names.tsx:machineId", null)
  const name = draft.trim().toLowerCase()
  const port = Number(portText)
  const picked = useMachine(machineId).data
  const needsMachine = scope !== "all_machines"
  const nameProblem =
    name && !portNamePattern.test(name) ? "Use lowercase letters, digits and dashes. Not only digits." : undefined
  const portProblem = portText && !validPort(port) ? "A port is a number from 1 to 65535." : undefined
  const denied =
    scope === "machine" && picked && !wide && !picked.can_manage ? "You can’t manage this machine." : undefined
  const ready = name && !nameProblem && portText && !portProblem && (!needsMachine || machineId) && !denied
  const add = useMutation({
    mutationFn: () =>
      setPortName(workspace?.id ?? "", {
        scope,
        name,
        port,
        ...(needsMachine && machineId ? { machine_id: machineId } : {}),
      }),
    onSuccess: async (record) => {
      await queryClient.invalidateQueries({ queryKey: ["port-names"] })
      toast.success(`${portNameAddress(record, domain)} added`)
      onClose()
    },
  })
  const error = nameProblem ?? portProblem ?? denied ?? (add.isError ? <ErrorMessage error={add.error} /> : undefined)
  return (
    <Dialog open onOpenChange={(next) => !next && !add.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Add a port name</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (ready) add.mutate()
          }}
        >
          <Field className="gap-1.5">
            <FieldLabel>Applies to</FieldLabel>
            <ToggleGroup
              value={[scope]}
              onValueChange={(next) => next[0] && setScope(next[0] as PortNameScope)}
              variant="outline"
              spacing={0}
            >
              <ToggleGroupItem value="machine">{scopeLabels.machine}</ToggleGroupItem>
              <ToggleGroupItem value="all_machines" disabled={!wide}>
                {scopeLabels.all_machines}
              </ToggleGroupItem>
              <ToggleGroupItem value="top_level" disabled={!wide}>
                {scopeLabels.top_level}
              </ToggleGroupItem>
            </ToggleGroup>
            {!wide && (
              <span className="text-xs text-muted-foreground">
                Names for all machines or at the top level need a workspace owner or admin.
              </span>
            )}
          </Field>
          {needsMachine && (
            <Field className="gap-1.5">
              <FieldLabel>Machine</FieldLabel>
              <MachinePicker value={machineId} onChange={setMachineId} />
            </Field>
          )}
          <Field data-invalid={Boolean(nameProblem)} className="gap-1.5">
            <FieldLabel htmlFor="port-name">Name</FieldLabel>
            <Input
              id="port-name"
              autoFocus
              placeholder="jellyfin"
              value={draft}
              onChange={(event) => setDraft(event.target.value)}
              aria-invalid={Boolean(nameProblem)}
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
            />
          </Field>
          <Field data-invalid={Boolean(portProblem)} className="gap-1.5">
            <FieldLabel htmlFor="port-name-port">Port</FieldLabel>
            <Input
              id="port-name-port"
              inputMode="numeric"
              placeholder="8096"
              value={portText}
              onChange={(event) => setPortText(event.target.value)}
              aria-invalid={Boolean(portProblem)}
              autoComplete="off"
              className="font-mono"
            />
            {error ? (
              <FieldError>{error}</FieldError>
            ) : (
              name &&
              domain && (
                <span className="truncate font-mono text-xs text-muted-foreground">
                  {portNameAddress(
                    { id: "", scope, name, port: 0, machine_alias: picked?.alias, shadowed: false },
                    domain,
                  )}
                </span>
              )
            )}
          </Field>
          <DialogFooter>
            <Button type="button" variant="secondary" size="lg" onClick={onClose} disabled={add.isPending}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={!ready || add.isPending}>
              {add.isPending ? "Adding…" : "Add name"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
