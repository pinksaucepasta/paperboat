"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useApiQuery, useMachine, type Machine } from "@/lib/api"
import { defaultName, discoveredQuery, neighborPorts, scanMachine, type Neighbor } from "@/lib/services"
import { cursorPageSize as servicesPageSize } from "@/lib/cursor-pages"
import { usePageParam } from "@/lib/use-page-param"
import { useShellState } from "@/lib/use-shell-state"
import { ErrorMessage } from "@/components/error-reference"
import { ListPager } from "@/components/list-pager"
import { LoadError } from "@/components/load-error"
import { MachinePicker } from "@/components/machine-picker"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"
import { ServicesEmpty } from "@/components/services/services-empty"
import type { PublishDraft } from "@/components/services/publish-dialog"

const matches = (item: Neighbor, q: string) =>
  [item.ip, item.mac ?? "", item.vendor ?? "", ...item.names].some((text) => text.toLowerCase().includes(q))

/** `_ssh._tcp` on 22 as "ssh 22". */
const announced = (item: Neighbor) =>
  item.mdns_services.map((service) => `${service.type.replace(/^_/, "").split(".")[0]} ${service.port}`).join(", ")

/**
 * What a machine's last scan found on its network: hosts that answered, with the names and services they announced.
 * A scan only looks; publishing a host is the button on its row. Pass `machine` on a machine's own tab; elsewhere
 * a picker chooses which machine's network to show.
 */
export function DiscoveredList({
  machine,
  q,
  onPublish,
}: {
  machine?: Machine
  q: string
  onPublish: (draft: PublishDraft) => void
}) {
  const [pickedId, setPickedId] = useShellState<string | null>("services/discovered-list.tsx:machine", null)
  const picked = useMachine(machine ? null : pickedId).data
  const target = machine ?? picked
  return (
    <div className="flex flex-col gap-3">
      {!machine && (
        <div className="flex min-h-8 items-center">
          <MachinePicker value={pickedId} onChange={setPickedId} />
        </div>
      )}
      {target ? (
        <Scan key={target.id} machine={target} q={q} onPublish={onPublish} />
      ) : (
        <p className="border-y border-divider py-3 text-sm text-muted-foreground">
          Pick a machine to scan its network.
        </p>
      )}
    </div>
  )
}

function Scan({ machine, q, onPublish }: { machine: Machine; q: string; onPublish: (draft: PublishDraft) => void }) {
  const queryClient = useQueryClient()
  const result = useApiQuery(discoveredQuery(machine.id))
  const pages = usePageParam(`discovered|${q}|${machine.id}`)
  const scan = useMutation({
    mutationFn: () => scanMachine(machine.id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: discoveredQuery(machine.id).queryKey }),
  })
  if (result.isError) return <LoadError what="the scan" error={result.error} retry={() => result.refetch()} />
  const data = result.data
  const scanning = scan.isPending || data?.state === "pending"
  const scanButton = (primary: boolean) => (
    <Button
      size="lg"
      variant={primary ? "default" : "outline"}
      disabled={scanning || !machine.can_manage}
      onClick={() => scan.mutate()}
    >
      {scanning ? "Scanning…" : "Scan"}
    </Button>
  )
  const error = scan.isError ? <ErrorMessage error={scan.error} /> : data?.state === "failed" ? (data.error ?? "The scan failed.") : undefined
  if (data && !data.finished_at && !scanning && data.items.length === 0)
    return (
      <>
        <ServicesEmpty action={scanButton(true)} />
        {error && <p className="text-center text-sm text-destructive">{error}</p>}
      </>
    )

  const found = (data?.items ?? []).filter((item) => !q || matches(item, q.toLowerCase()))
  const shown = found.slice((pages.page - 1) * servicesPageSize, pages.page * servicesPageSize)
  return (
    <div className="flex flex-col gap-3">
      <div className="flex min-h-8 flex-wrap items-center gap-x-3 gap-y-1 text-sm text-muted-foreground">
        {scanButton(false)}
        {data?.finished_at && (
          <span>
            Last scanned <Time iso={data.finished_at} relative />
          </span>
        )}
        {error && <span className="text-destructive">{error}</span>}
      </div>
      <table className="w-full table-fixed text-sm">
        <colgroup>
          <col />
          <col className="hidden w-[24%] md:table-column" />
          <col className="hidden w-[16%] lg:table-column" />
          <col className="hidden w-[14%] sm:table-column" />
          <col className="w-28" />
        </colgroup>
        <thead className="border-b border-divider text-left text-xs text-muted-foreground">
          <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
            <th>Address</th>
            <th className="hidden md:table-cell">Announces</th>
            <th className="hidden lg:table-cell">Maker</th>
            <th className="hidden sm:table-cell">Last seen</th>
            <th aria-label="Actions" />
          </tr>
        </thead>
        {!data ? (
          <tbody>
            <TableRowsSkeleton
              rows={5}
              columns={[
                { bar: "w-40", second: "w-24" },
                { className: "hidden md:table-cell", bar: "w-24" },
                { className: "hidden lg:table-cell", bar: "w-20" },
                { className: "hidden sm:table-cell", bar: "w-16" },
                { empty: true },
              ]}
            />
          </tbody>
        ) : (
          <tbody className="divide-y divide-divider border-b border-divider">
            {shown.map((item) => (
              <tr key={item.ip} className="[&>td]:h-14 [&>td]:px-3">
                <td>
                  <div className="flex min-w-0 flex-col justify-center">
                    <span className="truncate font-mono text-code font-medium">{item.ip}</span>
                    <span className="truncate text-xs text-muted-foreground">{item.names.join(", ")}</span>
                  </div>
                </td>
                <td className="hidden truncate text-muted-foreground md:table-cell">{announced(item)}</td>
                <td className="hidden truncate text-muted-foreground lg:table-cell">{item.vendor}</td>
                <td className="hidden whitespace-nowrap text-muted-foreground sm:table-cell">
                  <Time iso={item.last_seen} relative />
                </td>
                <td className="text-right">
                  {item.published_service_id ? (
                    <span className="text-muted-foreground">Published</span>
                  ) : (
                    machine.can_manage && (
                      <Button
                        variant="outline"
                        aria-label={`Publish ${item.ip}`}
                        onClick={() =>
                          onPublish({
                            machineId: machine.id,
                            kind: "host",
                            target: item.ip,
                            name: defaultName(item),
                            ports: neighborPorts(item),
                          })
                        }
                      >
                        Publish
                      </Button>
                    )
                  )}
                </td>
              </tr>
            ))}
            {shown.length === 0 && (
              <tr>
                <td colSpan={5} className="h-14 px-3 text-center text-muted-foreground">
                  {q ? `No host matches “${q}”.` : `Nothing found on ${machine.alias}’s network.`}
                </td>
              </tr>
            )}
          </tbody>
        )}
      </table>
      <ListPager page={pages.page} size={servicesPageSize} total={found.length} go={pages.go} />
    </div>
  )
}
