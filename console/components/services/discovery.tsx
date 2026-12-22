"use client"

import { CircleNotchIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useDeferredValue, useState } from "react"
import { toast } from "sonner"
import { ApiError, useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import {
  defaultName,
  discoveredQuery,
  foundSubnets,
  neighborName,
  neighborPorts,
  publishService,
  scanMachine,
  servicesQuery,
  type Neighbor,
  type Service,
} from "@/lib/services"
import { cursorPageSize } from "@/lib/cursor-pages"
import { copyWithToast } from "@/lib/clipboard"
import { CopyText } from "@/components/copy-button"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { ListPager } from "@/components/list-pager"
import { SearchField } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { SectionHeading } from "@/components/section"
import type { PublishDraft } from "@/components/services/publish-dialog"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"

const matches = (item: Neighbor, q: string) =>
  [item.ip, item.mac ?? "", item.vendor ?? "", ...item.names].some((text) => text.toLowerCase().includes(q))

/** `_ssh._tcp` on 22 as "ssh 22", `_coap._udp` on 5683 as "coap 5683/udp". */
const announced = (item: Neighbor) =>
  item.mdns_services.map((service) => `${service.type.slice(1).split(".")[0]} ${service.port}${/\._udp\.?$/.test(service.type) ? "/udp" : ""}`).join(", ")

/** More rows than this get a search field. */
const searchable = 10

/**
 * The hosts a machine's last scan found on its network, each published with one click under a sensible name, or all of
 * them at once as a subnet. A scan only looks. Only those who manage the machine may scan it, so nobody else sees this.
 */
export function Discovery({
  machine,
  onPublish,
  onPublished,
}: {
  machine: Machine
  /** Opens the publish dialog: when one click was not enough, such as a name that is taken. */
  onPublish: (draft: PublishDraft) => void
  onPublished: (service: Service) => void
}) {
  const ws = useWorkspace()?.id ?? ""
  const queryClient = useQueryClient()
  const result = useApiQuery({ ...discoveredQuery(machine.id), enabled: machine.can_manage })
  // The list above, already in the cache: what is published, to show its address here.
  const services = useApiQuery(servicesQuery(ws, machine.id, "", 1)).data?.items ?? []
  const [search, setSearch] = useState("")
  const q = useDeferredValue(search.trim().toLowerCase())
  const [paged, setPaged] = useState({ q, page: 1 })
  const page = paged.q === q ? paged.page : 1
  const scan = useMutation({
    mutationFn: () => scanMachine(machine.id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["discovered", machine.id] }),
  })
  const publish = useMutation({
    mutationFn: (item: Neighbor) =>
      publishService(ws, {
        machine_id: machine.id,
        kind: "host",
        name: defaultName("host", item.ip, item.names),
        target: item.ip,
        ...(item.mdns_services.length && { ports: neighborPorts(item) }),
      }),
    onSuccess: async (service) => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ["services"] }),
        queryClient.invalidateQueries({ queryKey: ["discovered", machine.id] }),
      ])
      toast.success(`${service.name} published`, {
        description: service.address,
        action: service.address && {
          label: "Copy address",
          onClick: () => void copyWithToast(service.address ?? "", "Address"),
        },
      })
    },
    onError: (error, item) => {
      errorToast(`Couldn’t publish ${neighborName(item) ?? item.ip}`, error)
      if (error instanceof ApiError && error.code === "name_taken")
        onPublish({ machineId: machine.id, kind: "host", target: item.ip, hints: item.names, ports: neighborPorts(item) })
    },
  })
  const publishSubnet = useMutation({
    mutationFn: (target: string) =>
      publishService(ws, { machine_id: machine.id, kind: "subnet", name: defaultName("subnet", target), target }),
    onSuccess: async (service) => {
      await queryClient.invalidateQueries({ queryKey: ["services"] })
      onPublished(service)
    },
    onError: (error) => errorToast("Couldn’t publish the subnet", error),
  })
  if (!machine.can_manage) return null

  const data = result.data
  const scanning = scan.isPending || data?.state === "pending"
  const scanned = Boolean(data?.finished_at)
  const all = data?.items ?? []
  const found = all.filter((item) => !q || matches(item, q))
  const shown = found.slice((page - 1) * cursorPageSize, page * cursorPageSize)
  const subnet = foundSubnets(all).find((target) => !services.some((service) => service.target === target))
  const failure = scan.isError ? (
    <ErrorMessage error={scan.error} />
  ) : data?.state === "failed" && !scanning ? (
    (data.error || `${machine.alias} didn’t answer the scan.`)
  ) : undefined

  return (
    <section className="mt-10 flex flex-col gap-3">
      <SectionHeading
        title="Hosts on its network"
        action={
          <div className="flex items-center gap-2">
            {scanned && !scanning && (
              <span className="hidden text-xs text-muted-foreground sm:inline">
                Scanned <Time iso={data?.finished_at ?? ""} relative />
              </span>
            )}
            <Button
              size="lg"
              variant="outline"
              disabled={scanning || !data || !machine.online}
              onClick={() => scan.mutate()}
            >
              {scanning && <CircleNotchIcon data-icon="inline-start" className="animate-spin" />}
              {scanning ? "Scanning…" : scanned ? "Scan again" : "Scan"}
            </Button>
          </div>
        }
      />
      {failure && <p className="text-sm text-destructive">{failure}</p>}
      {result.isError ? (
        <LoadError what="the last scan" error={result.error} retry={() => result.refetch()} />
      ) : data && !all.length ? (
        !failure && (
          <p className="border-t border-divider py-6 text-sm text-muted-foreground" role="status">
            {scanning
              ? `${machine.alias} is looking around its network. This takes a few seconds.`
              : scanned
                ? `No hosts found. ${machine.alias} greeted the addresses near it and listened for hosts that announce themselves. Check that the host is on and on the same network. If you know its address, use Publish a service.`
                : machine.online
                ? `Find the computers, NAS and printers near ${machine.alias}, and publish them with one click.`
                : `${machine.alias} is offline. Scan its network when it is back.`}
          </p>
        )
      ) : (
        <>
          {(subnet || all.length > searchable) && (
            <div className="flex flex-wrap items-center justify-between gap-2">
              {all.length > searchable && (
                <div className="w-full sm:max-w-sm sm:flex-1">
                  <SearchField value={search} onChange={setSearch} placeholder="Search hosts" />
                </div>
              )}
              {subnet && (
                <p className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-muted-foreground">
                  Want all of them?
                  <Button
                    variant="secondary"
                    size="lg"
                    disabled={publishSubnet.isPending}
                    onClick={() => publishSubnet.mutate(subnet)}
                  >
                    {publishSubnet.isPending ? "Publishing…" : `Publish subnet ${subnet}`}
                  </Button>
                </p>
              )}
            </div>
          )}
          <table className="w-full table-fixed text-sm">
            <colgroup>
              <col />
              <col className="hidden w-[24%] sm:table-column" />
              <col className="hidden w-[24%] lg:table-column" />
              <col className="w-44" />
            </colgroup>
            <thead className="border-b border-divider text-left text-xs text-muted-foreground">
              <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
                <th>Host</th>
                <th className="hidden sm:table-cell">On its network</th>
                <th className="hidden lg:table-cell">Offers</th>
                <th aria-label="Publish" />
              </tr>
            </thead>
            <tbody className="divide-y divide-divider border-b border-divider">
              {!data && (
                <TableRowsSkeleton
                  rows={3}
                  columns={[
                    { bar: "w-32", second: "w-24" },
                    { className: "hidden sm:table-cell", bar: "w-24" },
                    { className: "hidden lg:table-cell", bar: "w-28" },
                    { empty: true },
                  ]}
                />
              )}
              {shown.map((item) => (
                <HostRow
                  key={item.ip}
                  item={item}
                  address={services.find((service) => service.id === item.published_service_id)?.address}
                  publishing={publish.isPending && publish.variables.ip === item.ip}
                  onPublish={() => publish.mutate(item)}
                />
              ))}
            </tbody>
          </table>
          {data && !shown.length && (
            <p className="py-6 text-center text-sm text-muted-foreground">
              No hosts match
            </p>
          )}
          <ListPager
            page={page}
            size={cursorPageSize}
            total={found.length}
            go={(next) => setPaged({ q, page: next })}
          />
        </>
      )}
    </section>
  )
}

function HostRow({
  item,
  address,
  publishing,
  onPublish,
}: {
  item: Neighbor
  /** Its address once it is published. */
  address?: string
  publishing: boolean
  onPublish: () => void
}) {
  const name = neighborName(item)
  return (
    <tr className="transition-colors hover:bg-surface [&>td]:h-14 [&>td]:px-3">
      <td>
        <div className="flex min-w-0 flex-col">
          <span className="truncate font-medium">{name ?? "Unnamed host"}</span>
          <span className="truncate text-xs text-muted-foreground">
            <span className="sm:hidden">{item.ip}</span>
            {item.vendor && item.vendor !== name && (
              <>
                <span className="sm:hidden"> · </span>
                {item.vendor}
              </>
            )}
          </span>
        </div>
      </td>
      <td className="hidden truncate text-muted-foreground tabular-nums sm:table-cell">{item.ip}</td>
      <td className="hidden truncate text-muted-foreground lg:table-cell">{announced(item)}</td>
      <td className="text-right">
        {address ? (
          <CopyText value={address} className="font-mono text-code" />
        ) : item.published_service_id ? (
          <span className="text-muted-foreground">Published</span>
        ) : (
          <Button variant="outline" aria-label={`Publish ${name ?? item.ip}`} disabled={publishing} onClick={onPublish}>
            {publishing ? "Publishing…" : "Publish"}
          </Button>
        )}
      </td>
    </tr>
  )
}
