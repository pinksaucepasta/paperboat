"use client"

import {
  ArrowSquareOutIcon,
  CopyIcon,
  PencilSimpleIcon,
  PlugsIcon,
  PlusIcon,
  PowerIcon,
  ShareNetworkIcon,
  TerminalWindowIcon,
  TrashIcon,
} from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useDeferredValue, useState } from "react"
import { toast } from "sonner"
import { meQuery, useApiQuery, useWorkspace, type Machine, type Workspace } from "@/lib/api"
import { copyWithToast } from "@/lib/clipboard"
import { cursorPageSize } from "@/lib/cursor-pages"
import { useLastCount } from "@/lib/last-count"
import { useShownService } from "@/lib/machine-domains"
import { connectLines, portsText } from "@/lib/service-commands"
import {
  allServicesQuery,
  browserUrl,
  exitId,
  readableName,
  servicesQuery,
  unpublishService,
  type Service,
} from "@/lib/services"
import { usePageParam } from "@/lib/use-page-param"
import { useShellHtml, useShellState } from "@/lib/use-shell-state"
import { useWorkspaceId } from "@/lib/workspace"
import { CopyText } from "@/components/copy-button"
import { InfoTip } from "@/components/info-tip"
import { ListPager } from "@/components/list-pager"
import { ConfirmAction, ListToolbar, useUrlFilter } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { MachineDot } from "@/components/machine-status"
import { RowMenus, type Entry } from "@/components/row-menus"
import { exitCommand, ExitNodePanel, StopOffering, useExitNodes } from "@/components/services/exit-nodes"
import { PublishDialog, type PublishDraft } from "@/components/services/publish-dialog"
import { ChangePortDialog, OpenPortDialog, RenameDialog } from "@/components/services/service-dialogs"
import { ServicePanel, useWake } from "@/components/services/service-panel"
import { serviceTypes, typeLabels, type ServiceType } from "@/components/services/service-types"
import { RememberedEmpty } from "@/components/remembered-empty"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Sheet, SheetContent } from "@/components/ui/sheet"

/**
 * Everything published in the workspace (the Machines page's Services tab) or through one machine (its own Services
 * tab), with the machines offered as exit nodes after it. A row opens how to connect and who may; a network opens its
 * devices.
 */
export function ServicesView({ machine }: { machine?: Machine }) {
  const workspace = useWorkspace()
  const ws = workspace?.id ?? ""
  const [search, setSearch] = useUrlFilter("q", "")
  const [typeText, setType] = useUrlFilter("type", "")
  const type = Object.hasOwn(serviceTypes, typeText) ? (typeText as ServiceType) : undefined
  const [openId, setOpen] = useUrlFilter("service", "")
  const [publishing, setPublishing] = useShellState<PublishDraft | null>("services/services-view.tsx:publishing", null)
  // A service just published, until the list that is being read again has it.
  const [fresh, setFresh] = useState<Service | null>(null)
  const q = useDeferredValue(search.trim())
  const pages = usePageParam(`services|${q}|${type}|${machine?.id ?? ""}`)
  // The type is filtered here, over every service: when one page holds them all, that page.
  const paged = useApiQuery(servicesQuery(ws, machine?.id, q, type ? 1 : pages.page))
  const more = Boolean(type && type !== "exit" && paged.data && paged.data.total > paged.data.items.length)
  const every = useApiQuery({ ...allServicesQuery(ws, machine?.id, q), enabled: more })
  const list = more ? every : paged
  const kept = type && list.data?.items.filter((service) => service.kind === type)
  const total = kept ? kept.length : (paged.data?.total ?? 0)
  // A link to a page the list no longer has shows its last one, as the server's answer does.
  const page = Math.min(pages.page, Math.max(1, Math.ceil(total / cursorPageSize)))
  const items = kept ? kept.slice((page - 1) * cursorPageSize, page * cursorPageSize) : list.data?.items
  const exits = useExitNodes(!machine)
  const offered = machine ? (machine.exit_node_offered ? [machine] : []) : exits.items
  // After the last service, so a page of fifty stays one.
  const shownExits =
    items && (!type || type === "exit") && page * cursorPageSize >= total
      ? offered.filter((each) => `exit node ${each.alias}`.includes(q.toLowerCase()))
      : []
  const count = items && items.length + shownExits.length
  const lastRows = useLastCount(`services:${ws}:${machine?.id ?? ""}`, q || type ? undefined : count)
  const selected = list.data?.items.find((service) => service.id === openId) ?? (fresh?.id === openId ? fresh : undefined)
  const selectedExit = offered.find((each) => exitId(each.id) === openId)
  const team = workspace?.kind === "team"
  const none = paged.isSuccess && !paged.isPlaceholderData ? paged.data.total === 0 && !offered.length : undefined
  const shellHtml = useShellHtml()
  // Whether there were none last time: they load as the empty state then, not as a table.
  const lastEmpty = useLastCount(
    `services-empty:${useWorkspaceId()}:${machine?.id ?? ""}`,
    q || type || none === undefined ? undefined : Number(none),
  )

  const published = (service: Service) => {
    setPublishing(null)
    setFresh(service)
    setType("")
    // It must be on the page that is shown to be kept up to date while its ports are checked.
    setSearch((paged.data?.total ?? 0) >= cursorPageSize ? service.name : "")
    setOpen(service.id)
  }
  const offeredExit = (machineId: string) => {
    setPublishing(null)
    setType("")
    setSearch("")
    setOpen(exitId(machineId))
  }
  const publish = (
    <Button size="lg" onClick={() => setPublishing({})}>
      <PlusIcon data-icon="inline-start" />
      New service
    </Button>
  )

  const table = (
    <table className="w-full table-fixed text-sm">
      <colgroup>
        <col />
        <col className="hidden w-30 lg:table-column" />
        <col className="w-[52%] sm:w-[34%] xl:w-[29%]" />
        <col className="hidden w-[16%] md:table-column xl:w-[14%]" />
        {!machine && <col className="hidden w-[12%] xl:table-column" />}
        {team && <col className="hidden w-[12%] xl:table-column" />}
        <col className="w-12" />
      </colgroup>
      <thead className="border-b border-divider text-left text-xs text-muted-foreground">
        <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
          <th>
            <span className="inline-flex items-center gap-1">
              <span className="trim-cap">Service</span>
              <InfoTip label="About services">
                Something you open by name: an app on a machine, a device or a whole network near it. An exit node is a
                machine you browse the internet through.
              </InfoTip>
            </span>
          </th>
          <th className="hidden lg:table-cell">Type</th>
          <th>
            <span className="inline-flex items-center gap-1">
              <span className="trim-cap">Address</span>
              <InfoTip label="About addresses">
                The 127.100 address works in every app on your computers, the name in your browser.
              </InfoTip>
            </span>
          </th>
          <th className="hidden md:table-cell">Ports</th>
          {!machine && <th className="hidden xl:table-cell">Machine</th>}
          {team && <th className="hidden xl:table-cell">Published by</th>}
          <th aria-label="Actions" />
        </tr>
      </thead>
      <tbody className="divide-y divide-divider border-b border-divider">
        {!items && (
          <TableRowsSkeleton
            rows={lastRows || 5}
            list={machine ? undefined : "services:{workspace}:"}
            columns={[
              { bar: "w-24", second: "w-28" },
              { className: "hidden lg:table-cell", bar: "w-16" },
              // The address over the name; in the whole workspace's list most services have only the name.
              machine ? { bar: "w-28", second: "w-40" } : { bar: "w-44" },
              { className: "hidden md:table-cell", bar: "w-20" },
              !machine && { className: "hidden xl:table-cell", bar: "w-16" },
              team && { className: "hidden xl:table-cell", bar: "w-20" },
              { empty: true },
            ]}
          />
        )}
        {items?.map((service) => (
          <Row
            key={service.id}
            service={service}
            machine={machine}
            team={team}
            onOpen={() => setOpen(service.id)}
          />
        ))}
        {shownExits.map((each) => (
          <ExitRow
            key={each.id}
            machine={each}
            link={!machine}
            workspace={workspace}
            onOpen={() => setOpen(exitId(each.id))}
          />
        ))}
      </tbody>
    </table>
  )
  const form = (empty: boolean) => (
    <div className="flex flex-col gap-3">
      {empty ? (
        <Empty className="py-16">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <ShareNetworkIcon />
            </EmptyMedia>
            <EmptyTitle>No services yet</EmptyTitle>
            <EmptyDescription>Open apps, devices and networks by name, or browse through a machine.</EmptyDescription>
          </EmptyHeader>
          <EmptyContent>{publish}</EmptyContent>
        </Empty>
      ) : (
        <>
          <ListToolbar
            search={{ value: search, onChange: setSearch, placeholder: "Search services" }}
            filters={[
              { key: "type", label: "Type", value: type, options: typeLabels, onChange: (next) => setType(next ?? "") },
            ]}
          >
            {publish}
          </ListToolbar>
          <div>
            {list.isError && !items ? (
              <LoadError what="services" error={list.error} retry={() => list.refetch()} instead={table} />
            ) : (
              table
            )}
            {list.isError && items && <LoadError what="services" error={list.error} retry={() => list.refetch()} />}
            {exits.error && !machine && <LoadError what="exit nodes" error={exits.error} retry={() => exits.refetch()} />}
            {count === 0 && (
              <p className="py-12 text-center text-sm text-muted-foreground">No services match</p>
            )}
            {list.data && (
              <ListPager page={page} size={cursorPageSize} total={total} go={pages.go} />
            )}
          </div>
        </>
      )}
    </div>
  )

  return (
    <>
      <section id="services" className="scroll-mt-20">
        {shellHtml ? (
          <RememberedEmpty name="services-empty" empty={form(true)}>
            {form(false)}
          </RememberedEmpty>
        ) : (
          form(!q && !type && (none ?? (list.isPending && lastEmpty === 1)))
        )}
      </section>
      {publishing && (
        <PublishDialog
          machine={machine}
          draft={publishing}
          onClose={() => setPublishing(null)}
          onPublished={published}
          onOffered={offeredExit}
        />
      )}
      <Sheet open={Boolean(selected ?? selectedExit)} onOpenChange={(next) => !next && setOpen("")}>
        <SheetContent className="gap-0 data-[side=right]:w-full data-[side=right]:sm:max-w-lg">
          {selected && (
            <ServicePanel
              key={selected.id}
              service={selected}
              onPublish={(draft) => {
                setOpen("")
                setPublishing(draft)
              }}
            />
          )}
          {selectedExit && <ExitNodePanel key={selectedExit.id} machine={selectedExit} onStopped={() => setOpen("")} />}
        </SheetContent>
      </Sheet>
    </>
  )
}

function TypeCell({ type }: { type: ServiceType }) {
  const { label, icon: TypeIcon } = serviceTypes[type]
  return (
    <td className="hidden lg:table-cell">
      <span className="flex items-center gap-2 text-muted-foreground">
        <TypeIcon className="size-4 shrink-0" />
        <span className="trim-cap whitespace-nowrap">{label}</span>
      </span>
    </td>
  )
}

/** What the service is, under its name. A LAN address is there to recognise the host, never to connect to. */
function what(service: Service): string {
  if (service.kind !== "port") return service.target ?? ""
  if (service.scope === "all_machines") return `Port ${service.port} on every machine`
  return `Port ${service.port}`
}

function Row({
  service: listed,
  machine,
  team,
  onOpen,
}: {
  service: Service
  machine?: Machine
  team: boolean
  onOpen: () => void
}) {
  const ws = useWorkspace()?.id ?? ""
  const me = useApiQuery(meQuery).data
  const service = useShownService(listed)
  const queryClient = useQueryClient()
  const [dialog, setDialog] = useShellState<"rename" | "port" | "open-port" | "remove" | null>(
    `services/services-view.tsx:dialog:${service.id}`,
    null,
  )
  const close = () => setDialog(null)
  const wake = useWake(service)
  const url = browserUrl(service)
  const ssh =
    service.address && connectLines(service.address, service.ports).find((line) => line.port === 22)?.text
  // A machine's own port is reached at the machine's address, which only the machine's page has.
  const address = service.address ?? (machine?.assigned_ip && service.port ? `${machine.assigned_ip}:${service.port}` : undefined)
  const denied = service.scope !== "all_machines" && !service.reachable_by_you
  const entries: Entry[] = [
    ...(ssh
      ? [entry("Copy ssh command", TerminalWindowIcon, () => void copyWithToast(ssh, "Command"))]
      : []),
    ...(service.kind === "subnet" ? [] : [entry("Copy name", CopyIcon, () => void copyWithToast(service.fqdn, "Name"))]),
    ...(url ? [entry("Open in browser", ArrowSquareOutIcon, () => window.open(url, "_blank", "noopener"))] : []),
    ...(service.kind === "host"
      ? [entry("Open on port…", ArrowSquareOutIcon, () => setDialog("open-port"))]
      : []),
    ...(service.mac ? [entry("Wake", PowerIcon, () => wake.mutate())] : []),
    ...(service.can_manage
      ? ([
          ...(service.kind === "subnet" ? [] : [{ kind: "separator" as const }]),
          entry("Rename…", PencilSimpleIcon, () => setDialog("rename")),
          ...(service.kind === "port" ? [entry("Change port…", PlugsIcon, () => setDialog("port"))] : []),
          { ...entry("Unpublish…", TrashIcon, () => setDialog("remove")), destructive: true },
        ] satisfies Entry[])
      : []),
  ]
  const row = (actions: React.ReactNode) => (
    <tr className="group relative transition-colors hover:bg-surface data-popup-open:bg-surface [&>td]:h-14 [&>td]:px-3">
      <td>
        <div className="flex min-w-0 flex-col items-start">
          <span className="flex h-[1lh] max-w-full items-center gap-2">
            <OpenRow name={service.name} onOpen={onOpen} />
            {denied && (
              <Badge variant="outline" className="font-normal text-muted-foreground trim-cap">
                No access
              </Badge>
            )}
          </span>
          <span className="max-w-full truncate text-xs text-muted-foreground">
            <span className="lg:hidden">{typeLabels[service.kind]} · </span>
            {service.shadowed ? `A machine named ${service.name} uses this name` : what(service)}
          </span>
        </div>
      </td>
      <TypeCell type={service.kind} />
      <td>
        <div className="flex min-w-0 flex-col items-start font-mono text-code">
          {service.kind === "subnet" ? (
            <span className="font-sans text-sm">
              {service.host_count === 1 ? "1 device" : `${service.host_count ?? 0} devices`}
            </span>
          ) : (
            <>
              {address && <CopyText value={address} />}
              <CopyText
                value={readableName(service.fqdn)}
                className={address ? "text-xs text-muted-foreground" : undefined}
              />
            </>
          )}
        </div>
      </td>
      <td className="hidden truncate md:table-cell">
        {service.kind === "port" ? (
          <span className="font-mono text-code">{service.port}</span>
        ) : (
          <span className={service.ports ? "font-mono text-code" : "text-muted-foreground"}>
            {service.kind === "subnet" ? "Any" : portsText(service.ports, service.ports_checking)}
          </span>
        )}
      </td>
      {!machine && (
        <td className="hidden truncate text-muted-foreground xl:table-cell">
          {service.machine_id ? (
            <Link
              href={`/machines/${service.machine_id}/services`}
              className="relative z-10 hover:text-foreground hover:underline"
            >
              {service.machine_alias}
            </Link>
          ) : (
            "Every machine"
          )}
        </td>
      )}
      {team && <td className="hidden truncate text-muted-foreground xl:table-cell">{service.created_by.id === me?.id ? "You" : service.created_by.display_name}</td>}
      <td className="text-right">{actions}</td>
    </tr>
  )
  if (!entries.length) return row(null)
  return (
    <RowMenus
      label={`Actions for ${service.name}`}
      entries={entries}
      row={row}
      dialogs={
        <>
          {dialog === "open-port" && <OpenPortDialog service={service} onClose={close} />}
          {dialog === "rename" && <RenameDialog service={service} onClose={close} />}
          {dialog === "port" && <ChangePortDialog service={service} onClose={close} />}
          <ConfirmAction
            open={dialog === "remove"}
            onOpenChange={(next) => !next && close()}
            title={`Unpublish ${service.name}?`}
            description={
              service.kind === "subnet"
                ? "The addresses of its devices stop working for everyone. The devices keep running."
                : "Its address and name stop working for everyone. It keeps running."
            }
            action="Unpublish"
            pending="Unpublishing…"
            mutation={{
              mutationFn: () => unpublishService(ws, service.id),
              onSuccess: async () => {
                await Promise.all([
                  queryClient.invalidateQueries({ queryKey: ["services"] }),
                  queryClient.invalidateQueries({ queryKey: ["discovered"] }),
                ])
                toast.success(`${service.name} unpublished`)
              },
            }}
          />
        </>
      }
    />
  )
}

/** The row's name, which opens it from anywhere on the row. */
const OpenRow = ({ name, onOpen }: { name: string; onOpen: () => void }) => (
  <button
    type="button"
    onClick={onOpen}
    className="min-w-0 rounded-sm text-left font-medium outline-none after:absolute after:inset-0 focus-visible:ring-2 focus-visible:ring-ring/30"
  >
    <span className="block truncate-x trim-cap">{name}</span>
  </button>
)

/** A machine offered as an exit node, in the same columns; its address is the command that uses it. */
function ExitRow({
  machine,
  link,
  workspace,
  onOpen,
}: {
  machine: Machine
  link: boolean
  workspace: Workspace | undefined
  onOpen: () => void
}) {
  const [stopping, setStopping] = useShellState(`services/services-view.tsx:stopping:${machine.id}`, false)
  const command = exitCommand(machine, workspace)
  const entries: Entry[] = [
    entry("Copy command", TerminalWindowIcon, () => void copyWithToast(command, "Command")),
    ...(machine.can_manage
      ? ([
          { kind: "separator" as const },
          { ...entry("Stop offering…", TrashIcon, () => setStopping(true)), destructive: true },
        ] satisfies Entry[])
      : []),
  ]
  return (
    <RowMenus
      label={`Actions for exit node ${machine.alias}`}
      entries={entries}
      row={(actions) => (
        <tr className="group relative transition-colors hover:bg-surface data-popup-open:bg-surface [&>td]:h-14 [&>td]:px-3">
          <td>
            <div className="flex min-w-0 flex-col items-start">
              <span className="flex h-[1lh] max-w-full items-center gap-2">
                <OpenRow name={machine.alias} onOpen={onOpen} />
                <MachineDot machine={machine} />
              </span>
              <span className="max-w-full truncate text-xs text-muted-foreground">
                <span className="lg:hidden">{typeLabels.exit}</span>
                <span className="max-lg:hidden">{machine.online ? "Online" : "Offline"}</span>
              </span>
            </div>
          </td>
          <TypeCell type="exit" />
          <td>
            <div className="flex min-w-0 font-mono text-code">
              <CopyText value={command} />
            </div>
          </td>
          <td className="hidden md:table-cell" />
          {link && (
            <td className="hidden truncate text-muted-foreground xl:table-cell">
              <Link href={`/machines/${machine.id}/services`} className="relative z-10 hover:text-foreground hover:underline">
                {machine.alias}
              </Link>
            </td>
          )}
          {workspace?.kind === "team" && <td className="hidden xl:table-cell" />}
          <td className="text-right">{actions}</td>
        </tr>
      )}
      dialogs={<StopOffering machine={machine} open={stopping} onOpenChange={setStopping} />}
    />
  )
}

const entry = (label: string, icon: Extract<Entry, { kind: "item" }>["icon"], onSelect: () => void) =>
  ({ kind: "item", label, icon, onSelect }) satisfies Entry
