"use client"

import { CircleNotchIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useDeferredValue, useEffect, useEffectEvent, useState } from "react"
import { useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { queryKeys } from "@/lib/query-keys"
import {
  discoveredQuery,
  foundSubnets,
  listeningPorts,
  listeningQuery,
  scanMachine,
  servicesQuery,
  singlePorts,
  usualApp,
  type Neighbor,
} from "@/lib/services"
import type { ServicePorts } from "@/lib/service-commands"
import { computerTitle } from "@/lib/machine-addresses"
import { CopyText } from "@/components/copy-button"
import { ErrorMessage } from "@/components/error-reference"
import { SearchField } from "@/components/list-toolbar"
import { PickList, PickRow } from "@/components/services/pick-list"
import { Time } from "@/components/time"
import { Button } from "@/components/button"

/*
 * What New service offers to choose from: the apps listening on the machine, and the devices and networks its last scan
 * found. A scan only looks, and only those who manage the machine may start one or read it.
 */

const matches = (item: Neighbor, q: string) =>
  [item.name ?? "", item.ip, item.mac ?? "", item.vendor ?? "", ...item.names].some((text) =>
    text.toLowerCase().includes(q),
  )

/** `_ssh._tcp` on 22 as "ssh 22", `_coap._udp` on 5683 as "coap 5683/udp". */
const announced = (item: Neighbor) =>
  item.mdns_services
    .map(
      (service) =>
        `${service.type.slice(1).split(".")[0]} ${service.port}${/\._udp\.?$/.test(service.type) ? "/udp" : ""}`,
    )
    .join(", ")

const asName = (name: string | undefined) => name && `as ${name}`

/** More rows than this get a search field. */
const searchable = 10

export function ListeningApps({
  machine,
  port,
  onPick,
}: {
  machine: Machine
  port: string
  onPick: (port: number) => void
}) {
  const listening = useApiQuery({ ...listeningQuery, enabled: machine.online })
  const found = listening.data?.find((item) => item.machine_id === machine.id)
  const ports = listeningPorts(found?.services ?? [])
  const workspace = useWorkspace()?.id
  const named = [...(found?.port_names ?? []), ...(found?.top_level_names ?? [])].filter(
    (each) => each.workspace === workspace,
  )
  return (
    <PickList
      title="Running"
      loading={machine.online && listening.isPending}
      note={
        !machine.online
          ? `${machine.alias} is offline. It works once it is back.`
          : listening.isError
            ? `Couldn’t read what is running. Type the port below.`
            : !ports.length && "Nothing found. Type the port below."
      }
    >
      {ports.map((each) => (
        <PickRow
          key={each}
          name={`Port ${each}`}
          detail={usualApp(each)}
          chosen={port === String(each)}
          done={asName(named.find((name) => name.port === each)?.name)}
          onPick={() => onPick(each)}
        />
      ))}
    </PickList>
  )
}

/** The open ports known of a device an app runs on. */
export function DevicePorts({
  device,
  port,
  onPick,
}: {
  device?: { ports?: ServicePorts; ports_checking: boolean }
  port: string
  onPick: (port: number) => void
}) {
  const ports = listeningPorts(singlePorts(device?.ports).map((each) => ({ port: each })))
  return (
    <PickList
      title="Open ports"
      loading={!device}
      note={
        !ports.length &&
        (device?.ports_checking ? "Checking which ports are open…" : "None known yet. Type the port below.")
      }
    >
      {ports.map((each) => (
        <PickRow
          key={each}
          name={`Port ${each}`}
          detail={usualApp(each)}
          chosen={port === String(each)}
          onPick={() => onPick(each)}
        />
      ))}
    </PickList>
  )
}

/** The last scan's devices, or the networks they are in. Scan is right there, with when it last ran. */
export function OnItsNetwork({
  machine,
  kind,
  target,
  onPick,
  scanNow,
  onScanNow,
}: {
  machine: Machine
  kind: "host" | "subnet"
  target: string
  onPick: (target: string, device?: Neighbor) => void
  /** Start a scan as this opens (the person asked for one already); `onScanNow` once it has. */
  scanNow?: boolean
  onScanNow?: () => void
}) {
  const ws = useWorkspace()?.id ?? ""
  const queryClient = useQueryClient()
  const result = useApiQuery(discoveredQuery(ws, machine.id))
  // What is published already, to show its address here.
  const services = useApiQuery(servicesQuery(ws, machine.id, "", 1)).data?.items ?? []
  const [search, setSearch] = useState("")
  const q = useDeferredValue(search.trim().toLowerCase())
  const scan = useMutation({
    mutationFn: () => scanMachine(machine.id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: queryKeys.discovered(ws, machine.id) }),
  })
  const startScan = useEffectEvent(() => {
    if (!scanNow || !machine.online) return
    onScanNow?.()
    scan.mutate()
  })
  useEffect(() => startScan(), [])
  const data = result.data
  const scanning = scan.isPending || data?.state === "pending"
  const all = data?.items ?? []
  const devices = all.filter((item) => !q || matches(item, q))
  const networks = foundSubnets(all)
  const failure = scan.isError ? (
    <ErrorMessage error={scan.error} />
  ) : result.isError ? (
    <ErrorMessage error={result.error} />
  ) : data?.state === "failed" && !scanning ? (
    data.error || `${machine.alias} didn’t answer the scan.`
  ) : undefined
  const some = kind === "host" ? devices.length : networks.length
  const note = scanning
    ? "Looking around. This takes a few seconds."
    : q
      ? "No devices match"
      : data?.finished_at
        ? `Nothing found. Check that it is on, or type its ${kind === "host" ? "address" : "range"} below.`
        : machine.online
          ? "Not scanned yet"
          : `${machine.alias} is offline. Scan when it is back.`
  return (
    <div className="flex flex-col gap-1.5">
      <PickList
        title={kind === "host" ? "Devices" : "Networks"}
        loading={result.isPending}
        note={!some && note}
        action={
          <span className="flex items-center gap-2">
            {data?.finished_at && !scanning && (
              <span className="whitespace-nowrap text-muted-foreground">
                <span className="max-sm:hidden">Scanned </span>
                <Time iso={data.finished_at} relative />
              </span>
            )}
            <Button
              type="button"
              variant="outline"
              disabled={scanning || result.isPending || !machine.online}
              onClick={() => scan.mutate()}
            >
              {scanning && <CircleNotchIcon data-icon="inline-start" className="animate-spin" />}
              {scanning ? "Scanning…" : data?.finished_at ? "Scan again" : "Scan"}
            </Button>
          </span>
        }
      >
        {kind === "host"
          ? devices.map((item) => {
              const name = item.name ?? item.ip
              const address = services.find((service) => service.id === item.published_service_id)?.address
              return (
                <PickRow
                  key={item.ip}
                  name={name}
                  detail={[!name.startsWith(item.vendor ?? "") && item.vendor, announced(item)]
                    .filter(Boolean)
                    .join(" · ")}
                  aside={item.ip}
                  chosen={target === item.ip}
                  done={
                    item.published_service_id &&
                    (address ? <CopyText value={address} title={computerTitle} className="font-mono" /> : true)
                  }
                  onPick={() => onPick(item.ip, item)}
                />
              )
            })
          : networks.map((network) => {
              const near = all.filter((item) =>
                item.ip.startsWith(network.slice(0, network.lastIndexOf(".") + 1)),
              ).length
              return (
                <PickRow
                  key={network}
                  name={network}
                  aside={near === 1 ? "1 device" : `${near} devices`}
                  chosen={target === network}
                  done={asName(services.find((service) => service.target === network)?.name)}
                  onPick={() => onPick(network)}
                />
              )
            })}
      </PickList>
      {kind === "host" && all.length > searchable && (
        <SearchField value={search} onChange={setSearch} placeholder={`Search ${all.length} devices`} />
      )}
      {failure && <p className="text-destructive">{failure}</p>}
    </div>
  )
}
