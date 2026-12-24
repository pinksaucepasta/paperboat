"use client"

import type { Machine } from "@/lib/api"
import { useMachineHostnames } from "@/lib/machine-domains"
import { computerTitle, phoneAddress, phoneTitle } from "@/lib/machine-addresses"
import { CopyRow, CopyText } from "@/components/copy-button"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Skeleton } from "@/components/ui/skeleton"

/** An address in full, however long the machine's name. */
const Whole = ({ children }: { children: string }) => <span className="block min-w-0 whitespace-normal wrap-anywhere">{children}</span>

/** Every name a machine has, each copied by clicking its row. */
function AddressList({ hostnames }: { hostnames: string[] }) {
  return (
    <>
      {hostnames.map((hostname) => (
        <CopyRow key={hostname} value={hostname} className="font-mono text-code">
          <Whole>{hostname}</Whole>
        </CopyRow>
      ))}
    </>
  )
}

/** The machines table's address cell: the default-domain address over the computer and phone IPs, each copying on click. */
export function MachineAddressStack({ machine }: { machine: Machine }) {
  const [hostname] = useMachineHostnames(machine.alias)
  return (
    <div className="flex min-w-0 flex-col items-start font-mono text-code">
      {/* Until the domain is known the address line holds its place, never "name." alone. */}
      {hostname ? <CopyText value={hostname} /> : <Skeleton className="my-[4px] h-3 w-40" />}
      <MachineIps computer={machine.assigned_ip} />
    </div>
  )
}

/** The computer IP over the phone IP under a name, without labels: each says which it is on hover. */
export function MachineIps({ computer }: { computer: string | undefined }) {
  const phone = phoneAddress(computer)
  const small = "text-xs text-muted-foreground"
  return (
    <>
      {computer && <CopyText value={computer} title={computerTitle} className={small} />}
      {phone && <CopyText value={phone} title={phoneTitle} className={small} />}
    </>
  )
}

/** The machine details' Address: the default-domain address and "+N"; clicking opens every address. */
export function MachineAddressDetail({ machine }: { machine: Machine }) {
  const hostnames = useMachineHostnames(machine.alias)
  if (hostnames.length <= 1)
    return hostnames[0] ? (
      <CopyRow value={hostnames[0]} className="-ml-2.5 font-mono text-code">
        <Whole>{hostnames[0]}</Whole>
      </CopyRow>
    ) : (
      <span className="text-muted-foreground">—</span>
    )
  return (
    <Popover>
      <PopoverTrigger className="-ml-2.5 flex w-full items-center justify-between gap-4 rounded-md py-1.5 pr-2 pl-2.5 text-left font-mono text-code outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring/30 data-popup-open:bg-accent">
        <Whole>{hostnames[0]}</Whole>
        <span className="shrink-0 font-sans text-xs text-muted-foreground">+{hostnames.length - 1}</span>
      </PopoverTrigger>
      {/* As wide as the row that opened it, so each copy icon sits under the "+N" you clicked. */}
      <PopoverContent align="start" className="w-(--anchor-width) gap-0 p-1">
        <AddressList hostnames={hostnames} />
      </PopoverContent>
    </Popover>
  )
}
