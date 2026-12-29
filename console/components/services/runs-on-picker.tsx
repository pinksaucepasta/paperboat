"use client"

import { DesktopIcon } from "@phosphor-icons/react"
import { useInfiniteQuery } from "@tanstack/react-query"
import { useMemo, useState } from "react"
import { useDebounced } from "@/hooks/use-debounced"
import { machineSearchQuery, useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { machineListQuery } from "@/lib/machine-list"
import { isPhone } from "@/lib/phones"
import { recentMachines, rememberMachine } from "@/lib/recent-machines"
import { servicesPagesQuery, subnetHostsPagesQuery, type Service } from "@/lib/services"
import { cn } from "@/lib/utils"
import { Button } from "@/components/button"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/command"
import { FieldPickerTrigger, pickerOption } from "@/components/crumb-picker"
import { suggestMachines } from "@/components/machine-picker"
import { MachineOptionLabel } from "@/components/machine-status"
import { StatusDot, WithDot } from "@/components/status-dot"
import { Popover, PopoverContent } from "@/components/ui/popover"
import { Skeleton } from "@/components/ui/skeleton"

/** Another device an app runs on, as the API takes it: a published device, or an address in a published network. */
export type Place = { on: string; target?: string }

/**
 * Everything an app can run on: machines (or only `fixed`), published devices of all machines of the workspace (or of
 * `fixed`), and devices found in published networks. Choosing a device sets the machine it goes through.
 */
export function RunsOnPicker({
  fixed,
  machine,
  place,
  selectedDevice,
  onSelect,
}: {
  fixed?: Machine
  machine?: Machine
  place: Place | null
  selectedDevice?: Service
  onSelect: (machineId: string, place: Place | null) => void
}) {
  const [open, setOpen] = useState(false)
  const [search, setSearch] = useState("")
  const q = useDebounced(search.trim(), 200)
  const lower = q.toLowerCase()
  const searching = q.length > 0
  const workspace = useWorkspace()
  const ws = workspace?.id ?? ""

  const machinePage = useApiQuery({
    ...machineListQuery(ws, "", {}, 1),
    enabled: open && !fixed && Boolean(ws),
  })
  const machineResults = useApiQuery({
    ...machineSearchQuery(ws, q),
    enabled: open && !fixed && Boolean(ws) && searching,
    placeholderData: (previous) => previous,
  })
  const suggestions = useMemo(
    () =>
      !fixed && machinePage.data
        ? suggestMachines(
            machinePage.data.items.filter((item) => !isPhone(item)),
            place ? null : (machine?.id ?? null),
            workspace ? recentMachines(workspace.id) : [],
          )
        : [],
    // Recents are read when the list opens; they only change by choosing here.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [fixed, machinePage.data, machine?.id, place, workspace, open],
  )
  const machines = fixed
    ? fixed.alias.toLowerCase().includes(lower)
      ? [fixed]
      : []
    : searching
      ? (machineResults.data?.items ?? [])
      : suggestions

  const baseServices = useInfiniteQuery({
    ...servicesPagesQuery(ws, fixed?.id, ""),
    enabled: open && Boolean(ws),
  })
  const searchedServices = useInfiniteQuery({
    ...servicesPagesQuery(ws, fixed?.id, q),
    enabled: open && Boolean(ws) && searching,
    placeholderData: (previous) => previous,
  })
  const activeServices = searching ? searchedServices : baseServices
  const baseItems = useMemo(() => baseServices.data?.pages.flatMap((page) => page.items) ?? [], [baseServices.data])
  const activeItems = useMemo(
    () => activeServices.data?.pages.flatMap((page) => page.items) ?? [],
    [activeServices.data],
  )
  const devices = activeItems.filter(
    (service): service is Service & { machine_id: string } => service.kind === "host" && Boolean(service.machine_id),
  )
  const networks = baseItems.filter(
    (service): service is Service & { machine_id: string } => service.kind === "subnet" && Boolean(service.machine_id),
  )
  const publishedKeys = useMemo(
    () =>
      new Set(
        [...baseItems, ...devices]
          .filter((service) => service.kind === "host" && service.machine_id && service.target)
          .map((service) => `${service.machine_id}\n${service.target}`),
      ),
    [baseItems, devices],
  )

  const busy = searching && (machineResults.isFetching || searchedServices.isFetching)
  const current = place
    ? place.target
      ? `host:${place.on}:${place.target}`
      : `device:${place.on}`
    : machine
      ? `machine:${machine.id}`
      : undefined
  const choose = (machineId: string, next: Place | null) => {
    setOpen(false)
    setSearch("")
    if (!fixed && workspace) rememberMachine(workspace.id, machineId)
    onSelect(machineId, next)
  }

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        setOpen(next)
        if (!next) setSearch("")
      }}
    >
      <FieldPickerTrigger>
        {place ? (
          place.target || selectedDevice ? (
            <span className="truncate-x min-w-0 text-foreground trim-cap">{place.target ?? selectedDevice?.name}</span>
          ) : (
            <Skeleton className="my-0.5 h-3.5 w-20" />
          )
        ) : machine ? (
          <WithDot dot={<StatusDot online={machine.online} />}>
            <span className="truncate-x min-w-0 text-foreground trim-cap">{machine.alias}</span>
          </WithDot>
        ) : (
          <span className="truncate-x min-w-0 text-muted-foreground trim-cap">Choose machine or device</span>
        )}
      </FieldPickerTrigger>
      <PopoverContent align="start" className="w-(--anchor-width) max-w-(--available-width) gap-0 p-0">
        <Command shouldFilter={false} defaultValue={current}>
          <CommandInput placeholder="Search machines or devices" value={search} onValueChange={setSearch} />
          <CommandList>
            <CommandEmpty>{busy ? "Searching…" : "No machines or devices found"}</CommandEmpty>
            {machines.length > 0 && (
              <CommandGroup heading="Machines">
                {machines.map((item) => (
                  <CommandItem
                    key={item.id}
                    value={`machine:${item.id}`}
                    className={cn(pickerOption, !place && item.id === machine?.id && "font-semibold")}
                    onSelect={() => choose(item.id, null)}
                  >
                    {fixed ? (
                      <>
                        <span className="flex min-w-0 flex-1" title={item.alias}>
                          <WithDot dot={<StatusDot online={item.online} />}>
                            <span className="truncate-x trim-cap">{item.alias}</span>
                          </WithDot>
                        </span>
                        <span className="shrink-0 font-normal text-muted-foreground">This machine</span>
                      </>
                    ) : (
                      <MachineOptionLabel machine={item} />
                    )}
                  </CommandItem>
                ))}
              </CommandGroup>
            )}
            {devices.length > 0 && (
              <CommandGroup heading="Devices">
                {devices.map((device) => (
                  <DeviceOption
                    key={device.id}
                    value={`device:${device.id}`}
                    name={device.name}
                    detail={
                      !fixed && device.machine_alias
                        ? [device.target, `via ${device.machine_alias}`].filter(Boolean).join(" · ")
                        : device.target
                    }
                    current={place?.on === device.id && !place.target}
                    onSelect={() => choose(device.machine_id, { on: device.id })}
                  />
                ))}
              </CommandGroup>
            )}
            {open &&
              networks.map((network) => (
                <NetworkDevices
                  key={network.id}
                  workspace={ws}
                  network={network}
                  fixed={Boolean(fixed)}
                  q={lower}
                  publishedKeys={publishedKeys}
                  current={place?.on === network.id ? place.target : undefined}
                  onSelect={(target) => choose(network.machine_id, { on: network.id, target })}
                />
              ))}
          </CommandList>
        </Command>
        {activeServices.hasNextPage && (
          <div className="border-t border-divider p-1.5">
            <Button
              type="button"
              variant="secondary"
              className="w-full"
              disabled={activeServices.isFetchingNextPage}
              onClick={() => void activeServices.fetchNextPage()}
            >
              {activeServices.isFetchingNextPage ? "Loading…" : "Load more"}
            </Button>
          </div>
        )}
      </PopoverContent>
    </Popover>
  )
}

function NetworkDevices({
  workspace,
  network,
  fixed,
  q,
  publishedKeys,
  current,
  onSelect,
}: {
  workspace: string
  network: Service & { machine_id: string }
  fixed: boolean
  q: string
  publishedKeys: Set<string>
  current?: string
  onSelect: (ip: string) => void
}) {
  const hosts = useInfiniteQuery(subnetHostsPagesQuery(workspace, network.id, q))
  const items = (hosts.data?.pages.flatMap((page) => page.items) ?? []).filter(
    (host) => !publishedKeys.has(`${network.machine_id}\n${host.ip}`),
  )
  if (!items.length && !hosts.hasNextPage) return null
  const heading =
    fixed || !network.machine_alias
      ? `Found in ${network.name}`
      : `Found in ${network.name} · via ${network.machine_alias}`
  return (
    <CommandGroup heading={heading}>
      {items.map((host) => (
        <DeviceOption
          key={host.ip}
          value={`host:${network.id}:${host.ip}`}
          name={host.name || host.ip}
          detail={host.name ? host.ip : undefined}
          current={current === host.ip}
          onSelect={() => onSelect(host.ip)}
        />
      ))}
      {hosts.hasNextPage && (
        <div className="px-1.5 py-1">
          <Button
            type="button"
            variant="secondary"
            className="w-full"
            disabled={hosts.isFetchingNextPage}
            onClick={() => void hosts.fetchNextPage()}
          >
            {hosts.isFetchingNextPage ? "Loading…" : "Load more"}
          </Button>
        </div>
      )}
    </CommandGroup>
  )
}

function DeviceOption({
  value,
  name,
  detail,
  current,
  onSelect,
}: {
  value: string
  name: string
  detail?: string
  current: boolean
  onSelect: () => void
}) {
  return (
    <CommandItem
      value={value}
      className={cn(pickerOption, "items-center", current && "font-semibold")}
      onSelect={onSelect}
    >
      <DesktopIcon className="shrink-0 text-muted-foreground" />
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="truncate">{name}</span>
        {detail && <span className="truncate text-xs font-normal text-muted-foreground">{detail}</span>}
      </span>
    </CommandItem>
  )
}
