"use client"

import { CircleNotchIcon, DesktopIcon } from "@phosphor-icons/react"
import { useInfiniteQuery, useIsFetching } from "@tanstack/react-query"
import { useMemo, useRef, useState } from "react"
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
  const inputRef = useRef<HTMLInputElement>(null)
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

  const devicesQuery = useInfiniteQuery({
    ...servicesPagesQuery(ws, fixed?.id, q, "host"),
    enabled: open && Boolean(ws),
    placeholderData: (previous) => previous,
  })
  const networksQuery = useInfiniteQuery({
    ...servicesPagesQuery(ws, fixed?.id, "", "subnet"),
    enabled: open && Boolean(ws),
  })
  const hostsFetching = useIsFetching({ queryKey: ["services", ws, "hosts-picker"] })

  const devices = useMemo(
    () =>
      (devicesQuery.data?.pages.flatMap((page) => page.items) ?? []).filter(
        (service): service is Service & { machine_id: string } => Boolean(service.machine_id),
      ),
    [devicesQuery.data],
  )
  const networks = useMemo(
    () =>
      (networksQuery.data?.pages.flatMap((page) => page.items) ?? []).filter(
        (service): service is Service & { machine_id: string } => Boolean(service.machine_id),
      ),
    [networksQuery.data],
  )
  const publishedKeys = useMemo(
    () =>
      new Set(devices.filter((service) => service.target).map((service) => `${service.machine_id}\n${service.target}`)),
    [devices],
  )

  const activeMachines = fixed ? null : searching ? machineResults : machinePage
  const loading = Boolean(
    activeMachines?.isPending ||
    devicesQuery.isPending ||
    networksQuery.isPending ||
    (searching && (machineResults.isFetching || devicesQuery.isFetching)) ||
    hostsFetching > 0,
  )
  const hasError = Boolean(activeMachines?.isError || devicesQuery.isError || networksQuery.isError)
  const hasItems = machines.length > 0 || devices.length > 0
  const retryFailed = () => {
    inputRef.current?.focus()
    if (activeMachines?.isError) void activeMachines.refetch()
    if (devicesQuery.isError) void devicesQuery.refetch()
    if (networksQuery.isError) void networksQuery.refetch()
  }

  const current = place
    ? place.target
      ? `host:${place.on}:${place.target}`
      : `device:${place.on}`
    : machine
      ? `machine:${machine.id}`
      : undefined
  // The list loads in parts, and the menu would keep the highlight on whichever part came first, often the last row.
  // Once it is loaded, for each search, the highlight starts at the current choice or the first row.
  const [highlighted, setHighlighted] = useState("")
  const [startedFor, setStartedFor] = useState<string | null>(null)
  const ready = open && !loading && q === search.trim()
  if (ready && startedFor !== q) {
    setStartedFor(q)
    const first = machines[0] ? `machine:${machines[0].id}` : devices[0] ? `device:${devices[0].id}` : undefined
    const start = searching ? first : (current ?? first)
    if (start) setHighlighted(start)
  }
  if (!open && startedFor !== null) {
    setStartedFor(null)
    setHighlighted("")
  }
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
        <Command shouldFilter={false} value={highlighted} onValueChange={setHighlighted}>
          <CommandInput
            ref={inputRef}
            placeholder="Search machines or devices"
            value={search}
            onValueChange={setSearch}
          />
          <CommandList>
            {!loading && !hasError && <CommandEmpty>No machines or devices found</CommandEmpty>}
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
            {(devices.length > 0 || devicesQuery.hasNextPage) && (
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
                {devicesQuery.hasNextPage && (
                  <LoadMoreItem
                    value="load-more:devices"
                    label={devicesQuery.isFetchingNextPage ? "Loading…" : "Load more devices"}
                    disabled={devicesQuery.isFetchingNextPage}
                    onSelect={() => void devicesQuery.fetchNextPage()}
                  />
                )}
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
            {networksQuery.hasNextPage && (
              <CommandGroup>
                <LoadMoreItem
                  value="load-more:networks"
                  label={networksQuery.isFetchingNextPage ? "Loading…" : "Load more networks"}
                  disabled={networksQuery.isFetchingNextPage}
                  onSelect={() => void networksQuery.fetchNextPage()}
                />
              </CommandGroup>
            )}
          </CommandList>
        </Command>
        {loading && (
          <div
            role="status"
            className={cn(
              "flex items-center justify-center gap-2 text-sm text-muted-foreground",
              hasItems ? "border-t border-divider px-2.5 py-2" : "px-2.5 py-6",
            )}
          >
            <CircleNotchIcon className="size-3.5 animate-spin" />
            <span>Loading…</span>
          </div>
        )}
        {hasError && (
          <div
            role="alert"
            className={cn(
              "flex items-center justify-between gap-3 px-2.5 text-sm",
              hasItems || loading ? "border-t border-divider py-2" : "py-4",
            )}
          >
            <span className="min-w-0 text-destructive">Couldn’t load machines or devices.</span>
            <Button type="button" variant="outline" onClick={retryFailed}>
              Retry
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
    (host) => !host.service_id && !publishedKeys.has(`${network.machine_id}\n${host.ip}`),
  )
  const heading =
    fixed || !network.machine_alias
      ? `Found in ${network.name}`
      : `Found in ${network.name} · via ${network.machine_alias}`
  if (hosts.isError)
    return (
      <CommandGroup heading={heading}>
        <CommandItem
          value={`retry-network:${network.id}`}
          className={cn(pickerOption, "justify-between gap-3")}
          onSelect={() => void hosts.refetch()}
        >
          <span className="min-w-0 truncate text-destructive">Couldn’t load devices.</span>
          <span className="shrink-0 font-medium text-foreground">Retry</span>
        </CommandItem>
      </CommandGroup>
    )
  if (!items.length && !hosts.hasNextPage) return null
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
        <LoadMoreItem
          value={`load-more:network:${network.id}`}
          label={hosts.isFetchingNextPage ? "Loading…" : "Load more"}
          disabled={hosts.isFetchingNextPage}
          onSelect={() => void hosts.fetchNextPage()}
        />
      )}
    </CommandGroup>
  )
}

function LoadMoreItem({
  value,
  label,
  disabled,
  onSelect,
}: {
  value: string
  label: string
  disabled: boolean
  onSelect: () => void
}) {
  return (
    <CommandItem
      value={value}
      disabled={disabled}
      className={cn(pickerOption, "justify-center text-muted-foreground")}
      onSelect={onSelect}
    >
      {label}
    </CommandItem>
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
