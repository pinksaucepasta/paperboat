"use client"

import { WithDot } from "@/components/status-dot"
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
import { useDeferredValue, useState } from "react"
import { toast } from "sonner"
import { meQuery, useApiQuery, useMachine, useMachines, useWorkspace, type Machine, type Workspace } from "@/lib/api"
import { copyWithToast } from "@/lib/clipboard"
import { cursorPageSize } from "@/lib/cursor-pages"
import { useCount, useLastCount } from "@/lib/last-count"
import { useShownService } from "@/lib/machine-domains"
import { connectLines, portsText } from "@/lib/service-commands"
import {
  allServicesQuery,
  browserUrl,
  exitId,
  exitOffered,
  mayOfferExit,
  readableName,
  runsOn,
  servicesQuery,
  shouldDropFreshService,
  unpublishService,
  type Service,
} from "@/lib/services"
import { usePageParam } from "@/lib/use-page-param"
import { useShellState } from "@/lib/use-shell-state"
import { CopyText } from "@/components/copy-button"
import { computerTitle } from "@/lib/machine-addresses"
import { HoverTip } from "@/components/hover-tip"
import { InfoTip } from "@/components/info-tip"
import { ListPager } from "@/components/list-pager"
import { ConfirmAction, ListToolbar, useUrlFilter, useUrlRequest } from "@/components/list-toolbar"
import { NewTunnelDialog } from "@/components/tunnels/new-tunnel"
import { LoadError } from "@/components/load-error"
import { MachineDot } from "@/components/machine-status"
import { RowMenus, type Entry } from "@/components/row-menus"
import { exitCommand, ExitNodePanel, StopOffering, useExitNodes } from "@/components/services/exit-nodes"
import { PublishDialog, type PublishDraft } from "@/components/services/publish-dialog"
import { ChangePortDialog, OpenPortDialog, RenameDialog } from "@/components/services/service-dialogs"
import { ServicePanel, useWake } from "@/components/services/service-panel"
import { serviceType, serviceTypes, typeLabels, type ServiceType } from "@/components/services/service-types"
import { ListOrEmpty } from "@/components/list-or-empty"
import { Time } from "@/components/time"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Sheet, SheetContent } from "@/components/sheet"
import { Table } from "@/components/data-table"
import { useMachineLoading } from "@/components/machine-shell"
import { TextSkeleton } from "@/components/skeletons"

/**
 * Everything published in the workspace (the Machines page's Services tab) or through one machine (its own Services
 * tab), with the machines offered as exit nodes after it. A row opens how to connect and who may; a network opens its
 * devices.
 */
export function ServicesView({ machine }: { machine?: Machine }) {
  const workspace = useWorkspace()
  const ws = workspace?.id ?? ""
  const me = useApiQuery(meQuery).data
  const [search, setSearch] = useUrlFilter("q", "")
  const [typeText, setType] = useUrlFilter("type", "")
  const type = Object.hasOwn(serviceTypes, typeText) ? (typeText as ServiceType) : undefined
  const [openId, setOpen] = useUrlFilter("service", "")
  const [publishing, setPublishing] = useShellState<PublishDraft | null>("services/services-view.tsx:publishing", null)
  // New tunnel for a service. Its panel is closed meanwhile; the phone app links to the open form.
  const [sharing, setSharing] = useState<Service | null>(null)
  const [tunnelAsked, tunnelDone] = useUrlRequest("tunnel")
  // A service just published, until the list that is being read again has it.
  const [fresh, setFresh] = useState<Service | null>(null)
  const q = useDeferredValue(search.trim())
  const pages = usePageParam(`services|${q}|${type}|${machine?.id ?? ""}`)
  // The type is filtered here, over every service: when one page holds them all, that page.
  const paged = useApiQuery(servicesQuery(ws, machine?.id, q, type ? 1 : pages.page))
  const more = Boolean(type && type !== "exit" && paged.data && paged.data.total > paged.data.items.length)
  const every = useApiQuery({ ...allServicesQuery(ws, machine?.id, q), enabled: more })
  const list = more ? every : paged
  const kept = type && list.data?.items.filter((service) => serviceType(service.kind) === type)
  const total = kept ? kept.length : (paged.data?.total ?? 0)
  // A link to a page the list no longer has shows its last one, as the server's answer does.
  const page = Math.min(pages.page, Math.max(1, Math.ceil(total / cursorPageSize)))
  const items = kept ? kept.slice((page - 1) * cursorPageSize, page * cursorPageSize) : list.data?.items
  const exits = useExitNodes(!machine)
  const offered = machine ? (exitOffered(machine, ws) ? [machine] : []) : exits.items
  // After the last service, so a page of fifty stays one.
  const shownExits =
    items && (!type || type === "exit") && page * cursorPageSize >= total
      ? offered.filter((each) => `exit node ${each.alias}`.includes(q.toLowerCase()))
      : []
  const count = items && items.length + shownExits.length
  const counted = "services:{workspace}:{machine}"
  const lastRows = useLastCount(counted, q || type ? undefined : count)
  // Which of the first rows have a second line, a bit each: an exit node has none, and a machine's own port also has its address.
  const loading = useMachineLoading()
  // Only a machine's own port has its address from the machine; in the workspace's list the machines are read for it.
  const ports = items?.some((service) => service.kind === "port" && service.machine_id)
  const all = useMachines(false, !machine && Boolean(ports))
  const machineOf = (service: Service) => machine ?? all.data?.find((each) => each.id === service.machine_id)
  const reading = loading || (!machine && Boolean(ports) && all.isPending)
  const twoLines = (has: (service: Service) => unknown) =>
    items?.slice(0, 30).reduce((sum, service, row) => sum + (has(service) ? 1 << row : 0), 0)
  const every30 = 2 ** 30 - 1
  const named = useCount("service-lines", q || type ? undefined : twoLines(() => true), every30)
  const addressed = useCount(
    "service-addresses",
    q || type || reading ? undefined : twoLines((service) => addressOf(service, machineOf(service))),
    every30,
  )
  const twoLine = (row: number, lines: number, className: string) => (
    <>
      <TextSkeleton line="h-5" className={className} />
      {(row > 29 || (lines & (1 << row)) !== 0) && <TextSkeleton line="text-xs" className="w-28" />}
    </>
  )
  const found = list.data?.items.find((service) => service.id === openId)
  const settled = q === search.trim() && list.isSuccess && !list.isPlaceholderData && !list.isFetching
  if (fresh && shouldDropFreshService({ freshId: fresh.id, openId, foundInList: Boolean(found), settled }))
    setFresh(null)
  const selected = found ?? (fresh?.id === openId ? fresh : undefined)
  const shared = sharing ?? (tunnelAsked ? selected : undefined)
  const sharedBy = useMachine(shared?.machine_id).data
  const selectedExit = offered.find((each) => exitId(each.id) === openId)
  const team = workspace?.kind === "team"
  const none = paged.isSuccess && !paged.isPlaceholderData ? paged.data.total === 0 && !offered.length : undefined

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

  // With none at all only the header is left of it; the empty state says the rest.
  const table = (empty: boolean) => (
    <Table
      lastLine
      items={
        empty
          ? []
          : items && [
              ...items.map((service): Listed => ({ id: service.id, service })),
              ...shownExits.map((exit): Listed => ({ id: exitId(exit.id), exit })),
            ]
      }
      rowKey={(row) => row.id}
      menu={(row, draw) =>
        row.exit ? (
          <ExitMenu machine={row.exit} workspace={workspace} row={draw} />
        ) : (
          <ServiceMenu service={row.service} row={draw} onPublish={setPublishing} />
        )
      }
      empty={empty ? undefined : "No services match"}
      placeholders={lastRows || 5}
      countKey={counted}
      columns={[
        {
          header: "Service",
          info: (
            <InfoTip label="About services">
              Something you open by name: an app on a machine, a device or a whole network near it. An exit node is a
              machine you browse the internet through.
            </InfoTip>
          ),
          className: "sm:w-[34%] xl:w-[28%]",
          loading: (row) => twoLine(row, named, "w-24"),
          cell: (row) => (
            <div className="flex min-w-0 flex-col items-start">
              <span className="flex h-[1lh] max-w-full items-center gap-2">
                <TypeIconMark type={row.exit ? "exit" : serviceType(row.service.kind)} />
                <WithDot dot={row.exit && <MachineDot machine={row.exit} />}>
                  <OpenRow name={row.exit ? row.exit.alias : row.service.name} onOpen={() => setOpen(row.id)} />
                </WithDot>
                {!row.exit && row.service.scope !== "all_machines" && !row.service.reachable_by_you && (
                  <Badge variant="outline" className="font-normal text-muted-foreground trim-cap">
                    No access
                  </Badge>
                )}
              </span>
              {!row.exit && (
                <span className="max-w-full truncate text-xs text-muted-foreground">{what(row.service, !machine)}</span>
              )}
            </div>
          ),
        },
        {
          header: "Address",
          info: (
            <InfoTip label="About addresses">
              <span>Name: on computers with pb, and on phones with the VPN on.</span>
              <span>IP: on computers with pb.</span>
            </InfoTip>
          ),
          className: "w-[52%] sm:w-[32%] xl:w-[33%]",
          cellClassName: "text-foreground",
          loading: (row) => twoLine(row, addressed, "w-44"),
          cell: (row) =>
            row.exit ? (
              <div className="flex min-w-0 font-mono text-code">
                <CopyText value={exitCommand(row.exit, workspace)} />
              </div>
            ) : (
              <ServiceAddress service={row.service} machine={machineOf(row.service)} reading={reading} />
            ),
        },
        {
          header: "Ports",
          // No width: what the others leave is its own.
          className: "hidden md:table-cell",
          cellClassName: "text-foreground",
          bar: "w-20",
          cell: ({ service }) =>
            service &&
            (service.port ? (
              <span className="font-mono text-code">{service.port}</span>
            ) : service.elsewhere ? (
              <span className="text-muted-foreground">In another network</span>
            ) : service.last_seen ? (
              <span className="text-muted-foreground">
                Last seen <Time iso={service.last_seen} relative />
              </span>
            ) : (
              <span className={service.ports?.length ? "font-mono text-code" : "text-muted-foreground"}>
                {service.kind === "subnet"
                  ? "Any"
                  : portsText(service.ports, service.ports_checking, service.ports_more)}
              </span>
            )),
        },
        team && {
          header: "Published by",
          className: "hidden w-[12%] xl:table-cell",
          bar: "w-20",
          cell: ({ service }) =>
            service && (service.created_by.id === me?.id ? "You" : service.created_by.display_name),
        },
      ]}
    />
  )
  const form = (empty: boolean) => (
    <div className="flex flex-col gap-3">
      <ListToolbar
        search={{ value: search, onChange: setSearch, placeholder: "Search services" }}
        filters={[
          { key: "type", label: "Type", value: type, options: typeLabels, onChange: (next) => setType(next ?? "") },
        ]}
      >
        {publish}
      </ListToolbar>
      <div>
        {empty ? (
          <>
            {table(true)}
            <Empty className="py-16">
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  <ShareNetworkIcon />
                </EmptyMedia>
                <EmptyTitle>No services yet</EmptyTitle>
                <EmptyDescription>
                  Open apps, devices and networks by name, or browse through a machine.
                </EmptyDescription>
              </EmptyHeader>
              <EmptyContent>{publish}</EmptyContent>
            </Empty>
          </>
        ) : (
          <>
            {list.isError && !items ? (
              <LoadError what="services" error={list.error} retry={() => list.refetch()} instead={table(false)} />
            ) : (
              table(false)
            )}
            {list.isError && items && <LoadError what="services" error={list.error} retry={() => list.refetch()} />}
            {exits.error && !machine && (
              <LoadError what="exit nodes" error={exits.error} retry={() => exits.refetch()} />
            )}
            {list.data && <ListPager page={page} size={cursorPageSize} total={total} go={pages.go} />}
          </>
        )}
      </div>
    </div>
  )

  return (
    <>
      <section id="services" className="scroll-mt-20">
        <ListOrEmpty isEmpty={q || type ? false : (none ?? (list.isError ? false : undefined))} empty={form(true)}>
          {form(false)}
        </ListOrEmpty>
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
      {shared && sharedBy && (
        <NewTunnelDialog
          machine={sharedBy}
          published={shared}
          onClose={() => {
            setSharing(null)
            tunnelDone()
          }}
        />
      )}
      <Sheet open={Boolean(selected ?? selectedExit) && !shared} onOpenChange={(next) => !next && setOpen("")}>
        <SheetContent className="gap-0 data-[side=right]:w-full data-[side=right]:sm:max-w-lg">
          {selected && (
            <ServicePanel
              key={selected.id}
              service={selected}
              onPublish={(draft) => {
                setOpen("")
                setPublishing(draft)
              }}
              onTunnel={setSharing}
            />
          )}
          {selectedExit && <ExitNodePanel key={selectedExit.id} machine={selectedExit} onStopped={() => setOpen("")} />}
        </SheetContent>
      </Sheet>
    </>
  )
}

/** A row: a service, or a machine offered as an exit node. */
type Listed = { id: string } & ({ service: Service; exit?: undefined } | { service?: undefined; exit: Machine })

/** The type's icon directly before the name: accessible name is the type, tooltip on hover, focus or tap. */
function TypeIconMark({ type }: { type: ServiceType }) {
  const { label, icon: TypeIcon } = serviceTypes[type]
  return (
    <HoverTip
      label={label}
      trigger={<span tabIndex={0} role="img" />}
      className="shrink-0 text-muted-foreground"
      content={<TypeIcon aria-hidden className="size-4" />}
    />
  )
}

/**
 * What the service is and which machine it goes through, under its name (on a machine's own page that goes unsaid). A LAN
 * address is there to recognise the host, never to connect to.
 */
function what(service: Service, through: boolean): string {
  if (service.kind === "host_port") return `Port ${service.port} on ${runsOn(service)}`
  if (service.kind === "port" && service.scope === "all_machines") return `Port ${service.port} on every machine`
  const it = service.kind === "port" ? `Port ${service.port}` : (service.target ?? "")
  return through && service.machine_alias ? `${it} via ${service.machine_alias}` : it
}

/** A machine's own port is reached at the machine's address. */
const addressOf = (service: Service, machine?: Machine) =>
  service.kind === "subnet"
    ? undefined
    : (service.address ??
      (machine?.assigned_ip && service.kind === "port" ? `${machine.assigned_ip}:${service.port}` : undefined))

function ServiceAddress({
  service: listed,
  machine,
  reading,
}: {
  service: Service
  machine?: Machine
  reading: boolean
}) {
  const service = useShownService(listed)
  const address = addressOf(service, machine)
  // The list can come before the machine itself.
  const waits = reading && service.kind === "port" && service.scope !== "all_machines"
  return (
    <div className="flex min-w-0 flex-col items-start font-mono text-code">
      {service.kind === "subnet" ? (
        <span className="font-sans text-sm">
          {service.host_count === 1 ? "1 device" : `${service.host_count ?? 0} devices`}
        </span>
      ) : (
        <>
          <CopyText value={readableName(service.fqdn)} />
          {address ? (
            <CopyText value={address} title={computerTitle} className="text-xs text-muted-foreground" />
          ) : (
            waits && <TextSkeleton line="text-xs" className="w-32" />
          )}
        </>
      )}
    </div>
  )
}

function ServiceMenu({
  service: listed,
  row,
  onPublish,
}: {
  service: Service
  onPublish: (draft: PublishDraft) => void
  row: (menu?: React.ReactNode) => React.ReactElement
}) {
  const ws = useWorkspace()?.id ?? ""
  const service = useShownService(listed)
  const queryClient = useQueryClient()
  const [dialog, setDialog] = useShellState<"rename" | "port" | "open-port" | "remove" | null>(
    `services/services-view.tsx:dialog:${service.id}`,
    null,
  )
  const close = () => setDialog(null)
  const wake = useWake(service, true)
  // The workspace's list has no machine for its rows; a device that can be woken asks for its sharing machine.
  const sharing = useMachine(service.mac ? service.machine_id : null).data
  const url = browserUrl(service)
  const apps = service.app_count
  const ssh = service.address && connectLines(service.address, service.ports).find((line) => line.port === 22)?.text
  const entries: Entry[] = [
    ...(ssh ? [entry("Copy ssh command", TerminalWindowIcon, () => void copyWithToast(ssh, "Command"))] : []),
    ...(service.kind === "subnet"
      ? []
      : [entry("Copy name", CopyIcon, () => void copyWithToast(service.fqdn, "Name"))]),
    ...(url ? [entry("Open in browser", ArrowSquareOutIcon, () => window.open(url, "_blank", "noopener"))] : []),
    ...(service.kind === "host" ? [entry("Open on port", ArrowSquareOutIcon, () => setDialog("open-port"))] : []),
    ...(service.mac ? [{ ...entry("Wake", PowerIcon, () => wake.mutate()), disabled: sharing?.online === false }] : []),
    ...(service.can_maintain
      ? ([
          ...(service.kind === "subnet" ? [] : [{ kind: "separator" as const }]),
          ...(service.kind === "host"
            ? [
                entry("New app on it", PlusIcon, () =>
                  onPublish({ machineId: service.machine_id, kind: "port", place: { on: service.id } }),
                ),
              ]
            : []),
          entry("Rename", PencilSimpleIcon, () => setDialog("rename")),
          ...(service.port && service.can_manage ? [entry("Change port", PlugsIcon, () => setDialog("port"))] : []),
          { ...entry("Unpublish", TrashIcon, () => setDialog("remove")), destructive: true },
        ] satisfies Entry[])
      : []),
  ]
  if (!entries.length) return row()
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
            description={`${
              service.kind === "subnet"
                ? "The addresses of its devices stop working for everyone. The devices keep running."
                : "Its address and name stop working for everyone. It keeps running."
            }${apps ? ` ${apps === 1 ? "The app" : `The ${apps} apps`} published on it ${apps === 1 ? "ends" : "end"} too.` : ""}`}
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

/** An exit node's menu; its address is the command that uses it. */
function ExitMenu({
  machine,
  workspace,
  row,
}: {
  machine: Machine
  workspace: Workspace | undefined
  row: (menu: React.ReactNode) => React.ReactElement
}) {
  const [stopping, setStopping] = useShellState(`services/services-view.tsx:stopping:${machine.id}`, false)
  const me = useApiQuery(meQuery).data
  const command = exitCommand(machine, workspace)
  const entries: Entry[] = [
    entry("Copy command", TerminalWindowIcon, () => void copyWithToast(command, "Command")),
    ...(mayOfferExit(machine, me)
      ? ([
          { kind: "separator" as const },
          { ...entry("Stop offering", TrashIcon, () => setStopping(true)), destructive: true },
        ] satisfies Entry[])
      : []),
  ]
  return (
    <RowMenus
      label={`Actions for exit node ${machine.alias}`}
      entries={entries}
      row={row}
      dialogs={<StopOffering machine={machine} open={stopping} onOpenChange={setStopping} />}
    />
  )
}

const entry = (label: string, icon: Extract<Entry, { kind: "item" }>["icon"], onSelect: () => void) =>
  ({ kind: "item", label, icon, onSelect }) satisfies Entry
