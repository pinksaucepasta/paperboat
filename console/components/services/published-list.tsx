"use client"

import {
  ArrowSquareOutIcon,
  CopyIcon,
  PencilSimpleIcon,
  PowerIcon,
  TerminalWindowIcon,
  TrashIcon,
} from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { toast } from "sonner"
import { useApiQuery, type Machine } from "@/lib/api"
import { copyWithToast } from "@/lib/clipboard"
import {
  openPortUrl,
  openUrl,
  renameService,
  serviceNamePattern,
  servicesQuery,
  sshCommand,
  unpublishService,
  validPort,
  wakeService,
  type Service,
} from "@/lib/services"
import { cursorPageSize } from "@/lib/cursor-pages"
import { usePageParam } from "@/lib/use-page-param"
import { CopyText } from "@/components/copy-button"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { ListPager } from "@/components/list-pager"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { StatusDot } from "@/components/machine-status"
import { RowMenus, type Entry } from "@/components/row-menus"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { PortsCell } from "@/components/services/ports-cell"
import { PublishButton, ServicesEmpty } from "@/components/services/services-empty"

const target = (service: Service) => (service.kind === "port" ? "This machine" : (service.target ?? ""))

/**
 * The services people may see: everything published on every machine (Network), or on one machine (its Services tab,
 * where the Machine column would only repeat it). The server pages and searches the list.
 */
export function PublishedList({
  machine,
  q,
  onPublish,
}: {
  machine?: Machine
  q: string
  onPublish: () => void
}) {
  const pages = usePageParam(`published|${q}|${machine?.id ?? ""}`)
  const list = useApiQuery(servicesQuery(machine?.id, q, pages.page))
  if (list.isError) return <LoadError what="services" error={list.error} retry={() => list.refetch()} />
  if (list.data && list.data.total === 0 && !q) return <ServicesEmpty action={<PublishButton onClick={onPublish} />} />
  const shown = list.data?.items ?? []
  const showMachine = !machine
  return (
    <div>
      <table className="w-full table-fixed text-sm">
        <colgroup>
          <col />
          <col className="hidden w-[12%] xl:table-column" />
          <col className="hidden w-[14%] md:table-column" />
          <col className="hidden w-[20%] lg:table-column" />
          {showMachine && <col className="hidden w-[12%] lg:table-column" />}
          <col className="hidden w-[12%] xl:table-column" />
          <col className="hidden w-[14%] sm:table-column" />
          <col className="w-12" />
        </colgroup>
        <thead className="border-b border-divider text-left text-xs text-muted-foreground">
          <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
            <th>Name</th>
            <th className="hidden xl:table-cell">Address</th>
            <th className="hidden md:table-cell">Target</th>
            <th className="hidden lg:table-cell">Ports</th>
            {showMachine && <th className="hidden lg:table-cell">Machine</th>}
            <th className="hidden xl:table-cell">Published by</th>
            <th className="hidden sm:table-cell">You can reach</th>
            <th className="w-12" aria-label="Actions" />
          </tr>
        </thead>
        {list.isPending ? (
          <tbody>
            <TableRowsSkeleton
              rows={5}
              columns={[
                { bar: "w-48", second: "w-24" },
                { className: "hidden xl:table-cell", bar: "w-24" },
                { className: "hidden md:table-cell", bar: "w-24" },
                { className: "hidden lg:table-cell", bar: "w-16" },
                showMachine && { className: "hidden lg:table-cell", bar: "w-16" },
                { className: "hidden xl:table-cell", bar: "w-20" },
                { className: "hidden sm:table-cell", bar: "w-12", dot: true },
                { empty: true },
              ]}
            />
          </tbody>
        ) : (
          <tbody className="divide-y divide-divider border-b border-divider">
            {shown.map((service) => (
              <Row key={service.id} service={service} showMachine={showMachine} />
            ))}
            {shown.length === 0 && (
              <tr>
                <td colSpan={8} className="h-14 px-3 text-center text-muted-foreground">
                  No service matches “{q}”.
                </td>
              </tr>
            )}
          </tbody>
        )}
      </table>
      <ListPager page={pages.page} size={cursorPageSize} total={list.data?.total ?? 0} go={pages.go} />
    </div>
  )
}

function Row({ service, showMachine }: { service: Service; showMachine: boolean }) {
  const queryClient = useQueryClient()
  const [renaming, setRenaming] = useState(false)
  const [removing, setRemoving] = useState(false)
  const [openingPort, setOpeningPort] = useState(false)
  const url = openUrl(service)
  const ssh = sshCommand(service)
  const entries: Entry[] = [
    { kind: "item", label: "Copy address", icon: CopyIcon, onSelect: () => void copyWithToast(service.fqdn, "Address") },
    ...(service.address
      ? [
          {
            kind: "item",
            label: "Copy IP address",
            icon: CopyIcon,
            onSelect: () => void copyWithToast(service.address ?? "", "IP address"),
          } satisfies Entry,
        ]
      : []),
    ...(ssh
      ? [
          {
            kind: "item",
            label: "Copy ssh command",
            icon: TerminalWindowIcon,
            onSelect: () => void copyWithToast(ssh, "Command", "Run it in your terminal app."),
          } satisfies Entry,
        ]
      : []),
    ...(url
      ? [
          {
            kind: "item",
            label: "Open",
            icon: ArrowSquareOutIcon,
            onSelect: () => window.open(url, "_blank", "noopener"),
          } satisfies Entry,
        ]
      : []),
    ...(service.kind === "host"
      ? [
          {
            kind: "item",
            label: "Open on port…",
            icon: ArrowSquareOutIcon,
            onSelect: () => setOpeningPort(true),
          } satisfies Entry,
        ]
      : []),
    ...(service.kind === "host" && service.mac
      ? [
          {
            kind: "item",
            label: "Wake",
            icon: PowerIcon,
            onSelect: () =>
              wakeService(service.id).then(
                () => toast.success(`Wake request sent to ${service.name}`),
                (error) => errorToast("Couldn’t send the wake request", error),
              ),
          } satisfies Entry,
        ]
      : []),
    ...(service.can_manage
      ? ([
          { kind: "separator" },
          { kind: "item", label: "Rename", icon: PencilSimpleIcon, onSelect: () => setRenaming(true) },
          { kind: "item", label: "Unpublish", icon: TrashIcon, destructive: true, onSelect: () => setRemoving(true) },
        ] satisfies Entry[])
      : []),
  ]
  const row = (actions: React.ReactNode) => (
    <tr className="group relative [&>td]:h-14 [&>td]:px-3 transition-colors hover:bg-surface data-popup-open:bg-surface">
      <td>
        <div className="flex min-w-0 flex-col justify-center">
          <CopyText value={service.fqdn} className="font-mono text-code font-medium" />
          {service.shadowed ? (
            <span className="truncate text-xs text-muted-foreground">
              A machine named {service.name} now uses this address.
            </span>
          ) : (
            <span className="truncate text-xs text-muted-foreground md:hidden">
              {target(service)}
            </span>
          )}
        </div>
      </td>
      <td className="hidden truncate font-mono text-code text-muted-foreground xl:table-cell">{service.address}</td>
      <td className="hidden truncate font-mono text-code md:table-cell">{target(service)}</td>
      <td className="hidden lg:table-cell">
        <PortsCell service={service} />
      </td>
      {showMachine && (
        <td className="hidden truncate lg:table-cell">
          <Link href={`/machines/${service.machine_id}`} className="relative z-10 hover:underline">
            {service.machine_alias}
          </Link>
        </td>
      )}
      <td className="hidden truncate text-muted-foreground xl:table-cell">
        {service.created_by.display_name}
      </td>
      <td className="hidden sm:table-cell">
        <span className="flex items-center gap-2">
          <StatusDot online={service.reachable_by_you} />
          <span className="trim-cap">{service.reachable_by_you ? "Yes" : "Not yet"}</span>
        </span>
      </td>
      <td className="text-right">{actions}</td>
    </tr>
  )
  return (
    <RowMenus
      label={`Actions for ${service.fqdn}`}
      entries={entries}
      row={row}
      dialogs={
        <>
          {openingPort && <OpenPortDialog service={service} onClose={() => setOpeningPort(false)} />}
          {renaming && <RenameDialog service={service} onClose={() => setRenaming(false)} />}
          <ConfirmAction
            open={removing}
            onOpenChange={setRemoving}
            title={`Unpublish ${service.fqdn}?`}
            description="The name stops working. The port or host itself keeps running."
            action="Unpublish"
            pending="Unpublishing…"
            mutation={{
              mutationFn: () => unpublishService(service.id),
              onSuccess: async () => {
                await queryClient.invalidateQueries({ queryKey: ["services"] })
                toast.success(`${service.fqdn} unpublished`)
              },
            }}
          />
        </>
      }
    />
  )
}

/** Any port of a host opens in a browser; the listed ports only decide which ones other apps can connect to. */
function OpenPortDialog({ service, onClose }: { service: Service; onClose: () => void }) {
  const [text, setText] = useState("")
  const port = Number(text)
  const problem = text && !validPort(port) ? "A port is a number from 1 to 65535." : undefined
  return (
    <Dialog open onOpenChange={(next) => !next && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Open {service.fqdn} on a port</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            const url = openPortUrl(service, port)
            if (!url) return
            window.open(url, "_blank", "noopener")
            onClose()
          }}
        >
          <Field data-invalid={Boolean(problem)} className="gap-1.5">
            <FieldLabel htmlFor="open-port">Port</FieldLabel>
            <Input
              id="open-port"
              autoFocus
              inputMode="numeric"
              placeholder="8096"
              value={text}
              onChange={(event) => setText(event.target.value)}
              aria-invalid={Boolean(problem)}
              autoComplete="off"
              className="font-mono"
            />
            {problem ? (
              <FieldError>{problem}</FieldError>
            ) : (
              validPort(port) && (
                <span className="truncate font-mono text-xs text-muted-foreground">{port}.{service.fqdn}</span>
              )
            )}
          </Field>
          <DialogFooter>
            <Button type="button" variant="secondary" size="lg" onClick={onClose}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={!validPort(port)}>
              Open
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function RenameDialog({ service, onClose }: { service: Service; onClose: () => void }) {
  const queryClient = useQueryClient()
  const [draft, setDraft] = useState(service.name)
  const name = draft.trim().toLowerCase()
  const problem = name && !serviceNamePattern.test(name) ? "Use lowercase letters, digits and dashes. Not only digits." : undefined
  const rename = useMutation({
    mutationFn: () => renameService(service.id, name),
    onSuccess: async (renamed) => {
      await queryClient.invalidateQueries({ queryKey: ["services"] })
      toast.success(`Renamed to ${renamed.fqdn}`)
      onClose()
    },
  })
  const ready = name && name !== service.name && !problem
  return (
    <Dialog open onOpenChange={(next) => !next && !rename.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Rename {service.fqdn}</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (ready) rename.mutate()
          }}
        >
          <Field data-invalid={Boolean(problem) || rename.isError} className="gap-1.5">
            <FieldLabel htmlFor="rename-service">Name</FieldLabel>
            <Input
              id="rename-service"
              autoFocus
              value={draft}
              onChange={(event) => setDraft(event.target.value)}
              aria-invalid={Boolean(problem) || rename.isError}
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
            />
            {(problem || rename.isError) && (
              <FieldError>{problem ?? <ErrorMessage error={rename.error} />}</FieldError>
            )}
          </Field>
          <DialogFooter>
            <Button type="button" variant="secondary" size="lg" onClick={onClose} disabled={rename.isPending}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={!ready || rename.isPending}>
              {rename.isPending ? "Renaming…" : "Rename"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
