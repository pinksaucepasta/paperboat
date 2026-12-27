"use client"

import { DesktopIcon } from "@phosphor-icons/react"
import { useState } from "react"
import { useDebounced } from "@/hooks/use-debounced"
import { useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { subnetHostsQuery, type Service } from "@/lib/services"
import { cn } from "@/lib/utils"
import { FieldPickerTrigger, pickerOption } from "@/components/crumb-picker"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/command"
import { Popover, PopoverContent } from "@/components/ui/popover"

/** Another device an app runs on, as the API takes it: a published device, or an address in a published network. */
export type Place = { on: string; target?: string }

/** The machine itself, its published devices, and the devices found in its published networks. */
export function RunsOnPicker({
  machine,
  services,
  value,
  onChange,
}: {
  machine: Machine
  services: Service[]
  value: Place | null
  onChange: (place: Place | null) => void
}) {
  const [open, setOpen] = useState(false)
  const [search, setSearch] = useState("")
  const q = useDebounced(search.trim().toLowerCase(), 200)
  const devices = services.filter((service) => service.kind === "host")
  const shown = devices.filter((device) => `${device.name} ${device.target}`.toLowerCase().includes(q))
  const on = value && services.find((service) => service.id === value.on)
  const choose = (place: Place | null) => {
    setOpen(false)
    setSearch("")
    onChange(place)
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
        <span className="truncate-x min-w-0 text-foreground trim-cap">
          {value ? (value.target ?? on?.name) : machine.alias}
        </span>
      </FieldPickerTrigger>
      <PopoverContent align="start" className="w-(--anchor-width) max-w-(--available-width) gap-0 p-0">
        <Command shouldFilter={false}>
          <CommandInput placeholder="Search devices" value={search} onValueChange={setSearch} />
          <CommandList>
            <CommandEmpty>No devices found</CommandEmpty>
            {machine.alias.toLowerCase().includes(q) && (
              <CommandGroup>
                <Option
                  value="machine"
                  name={machine.alias}
                  detail="This machine"
                  current={!value}
                  onSelect={() => choose(null)}
                />
              </CommandGroup>
            )}
            {shown.length > 0 && (
              <CommandGroup heading="Devices">
                {shown.map((device) => (
                  <Option
                    key={device.id}
                    value={device.id}
                    name={device.name}
                    detail={device.target}
                    current={value?.on === device.id}
                    onSelect={() => choose({ on: device.id })}
                  />
                ))}
              </CommandGroup>
            )}
            {open &&
              services
                .filter((service) => service.kind === "subnet")
                .map((network) => (
                  <NetworkDevices
                    key={network.id}
                    network={network}
                    q={q}
                    // Offered above, under its name.
                    skip={devices.map((device) => device.target)}
                    current={value?.on === network.id ? value.target : undefined}
                    onSelect={(target) => choose({ on: network.id, target })}
                  />
                ))}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}

function NetworkDevices({
  network,
  q,
  skip,
  current,
  onSelect,
}: {
  network: Service
  q: string
  skip: (string | undefined)[]
  current?: string
  onSelect: (ip: string) => void
}) {
  const hosts = useApiQuery(subnetHostsQuery(useWorkspace()?.id ?? "", network.id, q, 1)).data?.items
  const items = hosts?.filter((host) => !skip.includes(host.ip)) ?? []
  if (!items.length) return null
  return (
    <CommandGroup heading={`Found in ${network.name}`}>
      {items.map((host) => (
        <Option
          key={host.ip}
          value={`${network.id} ${host.ip}`}
          name={host.name || host.ip}
          detail={host.name && host.ip}
          current={current === host.ip}
          onSelect={() => onSelect(host.ip)}
        />
      ))}
    </CommandGroup>
  )
}

function Option({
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
    <CommandItem value={value} className={cn(pickerOption, current && "font-semibold")} onSelect={onSelect}>
      <DesktopIcon className="text-muted-foreground" />
      <span className="min-w-0 flex-1 truncate">{name}</span>
      <span className="shrink-0 font-normal text-muted-foreground">{detail}</span>
    </CommandItem>
  )
}
