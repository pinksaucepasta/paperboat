"use client"

import { clientConfigQuery, useApiQuery, type Machine } from "@/lib/api"
import { useMachineHostnames, useServerDomain } from "@/lib/machine-domains"
import { addressTips, computerTitle, phoneAddress } from "@/lib/machine-addresses"
import { CopyRow, CopyText } from "@/components/copy-button"
import { Detail } from "@/components/detail"
import { InfoTip } from "@/components/info-tip"
import { Time } from "@/components/time"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { TextSkeleton } from "@/components/skeletons"

/** Every name a machine has, each copied by clicking its row. */
function AddressList({ hostnames }: { hostnames: string[] }) {
  return (
    <>
      {hostnames.map((hostname) => (
        <CopyRow key={hostname} value={hostname} className="font-mono text-code">
          {hostname}
        </CopyRow>
      ))}
    </>
  )
}

/** The machines table's address cell: the default-domain address over the computer IP, each copying on click. */
export function MachineAddressStack({ machine }: { machine: Machine }) {
  const [hostname] = useMachineHostnames(machine.alias)
  return (
    <div className="flex min-w-0 flex-col items-start font-mono text-code">
      {/* Until the domain is known the address line holds its place, never "name." alone. */}
      {hostname ? <CopyText value={hostname} /> : <TextSkeleton line="text-xs" className="w-40" />}
      {machine.assigned_ip && (
        <CopyText value={machine.assigned_ip} title={computerTitle} className="text-xs text-muted-foreground" />
      )}
    </div>
  )
}

/** The machine details' Address: the default-domain address and "+N"; clicking opens every address. */
export function MachineAddressDetail({ machine }: { machine: Machine }) {
  const hostnames = useMachineHostnames(machine.alias)
  const server = useServerDomain()
  const { isPending } = useApiQuery(clientConfigQuery)
  // As high as the copied address that comes.
  if (!hostnames.length && (server || isPending))
    return <TextSkeleton line="my-1.5 font-mono text-code" className="w-40" />
  if (hostnames.length <= 1)
    return hostnames[0] ? (
      <CopyRow value={hostnames[0]} className="-ml-2.5 font-mono text-code">
        {hostnames[0]}
      </CopyRow>
    ) : (
      <span className="text-muted-foreground">—</span>
    )
  return (
    <Popover>
      <PopoverTrigger className="-ml-2.5 flex w-full items-center justify-between gap-4 rounded-md py-1.5 pr-2 pl-2.5 text-left font-mono text-code outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring/30 data-popup-open:bg-accent">
        <span className="min-w-0 truncate" title={hostnames[0]}>
          {hostnames[0]}
        </span>
        <span className="shrink-0 font-sans text-xs text-muted-foreground">+{hostnames.length - 1}</span>
      </PopoverTrigger>
      {/* As wide as the row that opened it, so each copy icon sits under the "+N" you clicked. */}
      <PopoverContent align="start" className="w-(--anchor-width) gap-0 p-1">
        <AddressList hostnames={hostnames} />
      </PopoverContent>
    </Popover>
  )
}

/** The Computer IP and App IP rows of a machine's details, a phone's too. */
export function IpDetails({ machine }: { machine: Machine }) {
  const app = phoneAddress(machine.assigned_ip)
  return (
    <>
      {machine.assigned_ip && (
        <Detail label="Computer IP" tip={<IpTip name="Computer IP" />} mono copy={machine.assigned_ip}>
          {machine.assigned_ip}
        </Detail>
      )}
      {app && (
        <Detail label="App IP" tip={<IpTip name="App IP" />} mono copy={app}>
          {app}
        </Detail>
      )}
    </>
  )
}

export const IpTip = ({ name }: { name: "Computer IP" | "App IP" }) => (
  <InfoTip label={`About ${name}`}>{name === "App IP" ? addressTips.phone : addressTips.computer}</InfoTip>
)

export function LastSeenDetail({ machine }: { machine: Machine }) {
  if (!machine.online && !machine.last_seen_at) return null
  return (
    <Detail label="Last seen">{machine.online ? "Connected" : <Time iso={machine.last_seen_at!} relative />}</Detail>
  )
}
