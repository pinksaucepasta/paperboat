"use client"

import {
  ArrowSquareOutIcon,
  CopyIcon,
  DesktopIcon,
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
import { useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { copyWithToast } from "@/lib/clipboard"
import { cursorPageSize } from "@/lib/cursor-pages"
import { useLastCount } from "@/lib/last-count"
import { connectLines, portsText } from "@/lib/service-commands"
import { browserUrl, servicesQuery, unpublishService, type Service } from "@/lib/services"
import { usePageParam } from "@/lib/use-page-param"
import { useShellHtml, useShellState } from "@/lib/use-shell-state"
import { useWorkspaceId } from "@/lib/workspace"
import { CopyText } from "@/components/copy-button"
import { InfoTip } from "@/components/info-tip"
import { ListPager } from "@/components/list-pager"
import { ConfirmAction, ListToolbar, useUrlFilter } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { RowMenus, type Entry } from "@/components/row-menus"
import { Discovery } from "@/components/services/discovery"
import { ExitNodes } from "@/components/services/exit-nodes"
import { PublishDialog, type PublishDraft } from "@/components/services/publish-dialog"
import { ChangePortDialog, OpenPortDialog, RenameDialog } from "@/components/services/service-dialogs"
import { ServicePanel, useWake } from "@/components/services/service-panel"
import { RememberedEmpty } from "@/components/remembered-empty"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Sheet, SheetContent } from "@/components/ui/sheet"

const meaning = "A service is a port or a device on a machine’s network that you open by name."

/**
 * Everything published in the workspace (the Machines page's Services tab), or through one machine (its own Services
 * tab, which adds what a scan finds). A row opens the service: how to connect, its ports and who can reach it; a subnet opens its hosts.
 */
export function ServicesView({ machine }: { machine?: Machine }) {
  const workspace = useWorkspace()
  const ws = workspace?.id ?? ""
  const [search, setSearch] = useUrlFilter("q", "")
  const [openId, setOpen] = useUrlFilter("service", "")
  const [publishing, setPublishing] = useShellState<PublishDraft | null>("services/services-view.tsx:publishing", null)
  // A service just published, until the list that is being read again has it.
  const [fresh, setFresh] = useState<Service | null>(null)
  const q = useDeferredValue(search.trim())
  const pages = usePageParam(`services|${q}|${machine?.id ?? ""}`)
  const list = useApiQuery(servicesQuery(ws, machine?.id, q, pages.page))
  const items = list.data?.items
  const lastRows = useLastCount(`services:${ws}:${machine?.id ?? ""}`, q ? undefined : items?.length)
  const selected = items?.find((service) => service.id === openId) ?? (fresh?.id === openId ? fresh : undefined)
  const team = workspace?.kind === "team"
  const none = list.isSuccess && !list.isPlaceholderData ? list.data.total === 0 : undefined
  const shellHtml = useShellHtml()
  // Whether there were none last time: they load as the empty state then, not as a table.
  const lastEmpty = useLastCount(
    `services-empty:${useWorkspaceId()}:${machine?.id ?? ""}`,
    q || none === undefined ? undefined : Number(none),
  )

  const published = (service: Service) => {
    setPublishing(null)
    setFresh(service)
    // It must be on the page that is shown to be kept up to date while its ports are checked.
    setSearch((list.data?.total ?? 0) >= cursorPageSize ? service.name : "")
    setOpen(service.id)
  }
  const publish = (
    <Button size="lg" onClick={() => setPublishing({})}>
      <PlusIcon data-icon="inline-start" />
      New service
    </Button>
  )

  const form = (empty: boolean) => (
    <div className="flex flex-col gap-3">
      {empty ? (
        <Empty className="py-16">
          <EmptyHeader className="max-w-md">
            <EmptyMedia variant="icon">
              <ShareNetworkIcon />
            </EmptyMedia>
            <EmptyTitle>No services yet</EmptyTitle>
            <EmptyDescription>{meaning}</EmptyDescription>
          </EmptyHeader>
          <EmptyContent>{publish}</EmptyContent>
        </Empty>
      ) : (
        <>
          <ListToolbar search={{ value: search, onChange: setSearch, placeholder: "Search services" }}>
            {publish}
          </ListToolbar>
          <div>
            <table className="w-full table-fixed text-sm">
              <colgroup>
                <col />
                <col className="w-[52%] sm:w-[34%]" />
                <col className="hidden w-[18%] md:table-column" />
                {!machine && <col className="hidden w-[14%] lg:table-column" />}
                {team && <col className="hidden w-[14%] lg:table-column" />}
                <col className="w-12" />
              </colgroup>
              <thead className="border-b border-divider text-left text-xs text-muted-foreground">
                <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
                  <th>
                    <span className="inline-flex items-center gap-1">
                      <span className="trim-cap">Service</span>
                      <InfoTip label="About services">
                        {meaning} Port names are now services.
                      </InfoTip>
                    </span>
                  </th>
                  <th>
                    <span className="inline-flex items-center gap-1">
                      <span className="trim-cap">Address</span>
                      <InfoTip label="About addresses">
                        The 127.100 address works in every app on your computers. The name is the same service in your
                        browser, with HTTPS.
                      </InfoTip>
                    </span>
                  </th>
                  <th className="hidden md:table-cell">Ports</th>
                  {!machine && <th className="hidden lg:table-cell">Machine</th>}
                  {team && <th className="hidden lg:table-cell">Published by</th>}
                  <th aria-label="Actions" />
                </tr>
              </thead>
              <tbody className="divide-y divide-divider border-b border-divider">
                {list.isPending && (
                  <TableRowsSkeleton
                    rows={lastRows || 5}
                    list={machine ? undefined : "services:{workspace}:"}
                    columns={[
                      { bar: "w-24", second: "w-28" },
                      // The address over the name; in the whole workspace's list most services have only the name.
                      machine ? { bar: "w-28", second: "w-40" } : { bar: "w-44" },
                      { className: "hidden md:table-cell", bar: "w-20" },
                      !machine && { className: "hidden lg:table-cell", bar: "w-16" },
                      team && { className: "hidden lg:table-cell", bar: "w-20" },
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
              </tbody>
            </table>
            {list.isError && <LoadError what="services" error={list.error} retry={() => list.refetch()} />}
            {items?.length === 0 && (
              <p className="py-12 text-center text-sm text-muted-foreground">No services match</p>
            )}
            {list.data && (
              <ListPager page={list.data.page} size={cursorPageSize} total={list.data.total} go={pages.go} />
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
          form(!q && (none ?? (list.isPending && lastEmpty === 1)))
        )}
      </section>
      {!machine && (
        <div className="mt-10">
          <ExitNodes onOffer={() => setPublishing({ kind: "exit" })} />
        </div>
      )}
      {machine && <Discovery machine={machine} onPublish={setPublishing} onPublished={published} />}
      {publishing && (
        <PublishDialog
          machine={machine}
          draft={publishing}
          onClose={() => setPublishing(null)}
          onPublished={published}
        />
      )}
      <Sheet open={Boolean(selected)} onOpenChange={(next) => !next && setOpen("")}>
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
        </SheetContent>
      </Sheet>
    </>
  )
}

const kindIcons = { port: PlugsIcon, host: DesktopIcon, subnet: ShareNetworkIcon }

/** What the service is, under its name. A LAN address is there to recognise the host, never to connect to. */
function what(service: Service): string {
  if (service.kind !== "port") return service.target ?? ""
  if (service.scope === "all_machines") return `Port ${service.port} on every machine`
  return `Port ${service.port}`
}

/** `grafana.*.example.test` as people read it: every machine's own name goes in the middle. */
const readable = (fqdn: string) => fqdn.replace(".*.", ".<machine>.")

function Row({
  service,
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
  const queryClient = useQueryClient()
  const [dialog, setDialog] = useShellState<"rename" | "port" | "open-port" | "remove" | null>(
    `services/services-view.tsx:dialog:${service.id}`,
    null,
  )
  const close = () => setDialog(null)
  const wake = useWake(service)
  const Icon = kindIcons[service.kind]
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
        <div className="flex min-w-0 items-center gap-3">
          <Icon className="hidden size-4 shrink-0 text-muted-foreground sm:block" />
          <div className="flex min-w-0 flex-col items-start">
            <span className="flex h-[1lh] max-w-full items-center gap-2">
              <button
                type="button"
                onClick={onOpen}
                className="min-w-0 rounded-sm text-left font-medium outline-none after:absolute after:inset-0 focus-visible:ring-2 focus-visible:ring-ring/30"
              >
                <span className="block truncate-x trim-cap">{service.name}</span>
              </button>
              {denied && (
                <Badge variant="outline" className="font-normal text-muted-foreground trim-cap">
                  No access
                </Badge>
              )}
            </span>
            <span className="max-w-full truncate text-xs text-muted-foreground">
              {service.shadowed ? `A machine named ${service.name} uses this name` : what(service)}
            </span>
          </div>
        </div>
      </td>
      <td>
        <div className="flex min-w-0 flex-col items-start font-mono text-code">
          {service.kind === "subnet" ? (
            <span className="font-sans text-sm">
              {service.host_count === 1 ? "1 host" : `${service.host_count ?? 0} hosts`}
            </span>
          ) : (
            <>
              {address && <CopyText value={address} />}
              <CopyText
                value={readable(service.fqdn)}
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
        <td className="hidden truncate text-muted-foreground lg:table-cell">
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
      {team && <td className="hidden truncate text-muted-foreground lg:table-cell">{service.created_by.display_name}</td>}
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
                ? "The addresses of its hosts stop working for everyone. The hosts themselves keep running."
                : "Its address and name stop working for everyone. The service itself keeps running."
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

const entry = (label: string, icon: Extract<Entry, { kind: "item" }>["icon"], onSelect: () => void) =>
  ({ kind: "item", label, icon, onSelect }) satisfies Entry
