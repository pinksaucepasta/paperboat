"use client"

import { CaretRightIcon, CheckIcon, CircleNotchIcon } from "@phosphor-icons/react"
import { useMutation } from "@tanstack/react-query"
import {
  closedPorts,
  portList,
  ufwLine,
  type Selfhost,
  type Server,
  type ServerPort,
  type ServerPorts,
} from "@/lib/selfhost"
import { CommandBlock } from "@/components/command-block"
import { ErrorMessage } from "@/components/error-reference"
import { PanelSection } from "@/components/panel-section"
import { TextSkeleton } from "@/components/skeletons"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { ListTable } from "@/components/list-table"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"

const uses: Record<ServerPort["use"], string> = {
  pairing: "Paperboat reaches the node",
  https: "Tunnels in a browser",
  http3: "Tunnels in a browser, faster",
  http: "Sends http:// to https://",
  carrier: "Tunnels from computers",
  tcp_tunnels: "TCP tunnels",
  udp_tunnels: "UDP tunnels",
  relay: "Relay for computers",
  relay_address: "Finds direct connections",
  relay_web: "Relay, where only 443 gets out",
}

/** "TCP 7272" */
const portName = (port: ServerPort) => `${port.protocol.toUpperCase()} ${port.ports}`

const listed = (names: string[]) =>
  names.length < 2 ? names.join("") : `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`

/** What a server's firewall must let in: TCP and UDP, the closed ones named; what each port is for opens below. */
export function PortList({
  ports: known,
  checked,
  checking,
}: {
  /** Undefined while loading. */
  ports: ServerPort[] | undefined
  checked?: boolean
  checking?: boolean
}) {
  const ports = known ?? []
  return (
    <div className="flex min-w-0 flex-col gap-2" data-ports>
      <dl className="divide-y divide-divider border-y border-divider">
        {(["tcp", "udp"] as const).map((protocol) => {
          const mine = ports.filter((port) => port.protocol === protocol)
          const closed = closedPorts(mine)
          if (known && !mine.length) return null
          return (
            <div key={protocol} className="flex flex-col py-2 sm:flex-row sm:gap-4" data-protocol={protocol}>
              <dt className="w-8 shrink-0 text-muted-foreground">{protocol.toUpperCase()}</dt>
              <dd className="min-w-0 overflow-x-auto whitespace-nowrap">
                {known ? (
                  <span className="font-mono text-xs sm:text-code">{portList(mine)}</span>
                ) : (
                  <TextSkeleton className="w-64" />
                )}
                {closed.length > 0 && <span className="block text-destructive">Closed: {portList(closed)}</span>}
              </dd>
            </div>
          )
        })}
      </dl>
      <Collapsible className="group">
        <CollapsibleTrigger className="flex cursor-pointer items-center gap-1.5 rounded-sm text-muted-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/30">
          <CaretRightIcon className="size-3.5 group-data-open:rotate-90" aria-hidden />
          What each port does
        </CollapsibleTrigger>
        <CollapsibleContent className="mt-2">
          <PortTable ports={ports} checked={checked} checking={checking} />
        </CollapsibleContent>
      </Collapsible>
    </div>
  )
}

/** Port by port, and with `checked` what the last look from outside saw. */
function PortTable({ ports, checked, checking }: { ports: ServerPort[]; checked?: boolean; checking?: boolean }) {
  // Columns size by their content on a desktop, so "Closed: open TCP 7272" stays on one line.
  return (
    <ListTable className="sm:table-auto">
      <colgroup>
        <col />
        <col className="hidden sm:table-column" />
        {checked && <col className="w-28 sm:w-auto" />}
      </colgroup>
      <thead className="border-b border-divider text-left text-xs text-muted-foreground">
        <tr className="[&>th]:h-8 [&>th]:pr-3 [&>th]:font-normal">
          <th>Port</th>
          <th className="hidden sm:table-cell">For</th>
          {checked && <th>From outside</th>}
        </tr>
      </thead>
      <tbody className="divide-y divide-divider border-b border-divider">
        {ports.map((port) => (
          <tr key={portName(port)} className="[&>td]:py-1 [&>td]:pr-3 [&>td]:align-top" data-port={portName(port)}>
            <td>
              <span className="font-mono text-code whitespace-nowrap">{portName(port)}</span>
              <span className="block text-xs text-muted-foreground sm:hidden">{uses[port.use]}</span>
            </td>
            <td className="hidden text-muted-foreground sm:table-cell">{uses[port.use]}</td>
            {checked && (
              <td>
                {port.state === "open" ? (
                  <span className="flex items-center gap-1.5">
                    <CheckIcon weight="bold" className="size-3.5 text-success" />
                    Open
                  </span>
                ) : port.state === "closed" ? (
                  <span className="text-destructive sm:whitespace-nowrap">
                    Closed: open <span className="whitespace-nowrap">{portName(port)}</span>
                  </span>
                ) : checking ? (
                  <span className="flex items-center gap-1.5 text-muted-foreground">
                    <CircleNotchIcon className="size-3.5 animate-spin" />
                    Checking
                  </span>
                ) : (
                  <span className="text-muted-foreground">Not checked</span>
                )}
              </td>
            )}
          </tr>
        ))}
      </tbody>
    </ListTable>
  )
}

/** Who has to open the closed ports, and the command that does it on the server itself. */
export function ClosedPorts({ ports }: { ports: ServerPorts }) {
  const { rules, firewall } = ports
  const closed = rules.filter((port) => port.state === "closed")
  if (closed.length === 0) return null
  const names = listed(closed.map(portName))
  const them = closed.length > 1 ? "them" : "it"
  return (
    <div className="flex flex-col gap-2" data-closed-ports>
      <p>
        {firewall
          ? `This node’s own firewall (${firewall}) blocks ${names}. Run this command on the node:`
          : `This node lets ${names} in, so your cloud provider’s firewall blocks ${them}. Allow ${them} there from any address (security group or firewall rules).`}
      </p>
      {firewall && <CommandBlock command={firewall === "ufw" ? ufwLine(closed) : "pbh install"} />}
    </div>
  )
}

/** A server's ports as the last check from outside saw them, who has to open the closed ones, and Check again. */
export function ServerPortsSection({ source, server }: { source: Selfhost; server: Server }) {
  const { rules, checked_at, checking } = server.ports
  const check = useMutation({ mutationFn: () => source.checkPorts(server), onSuccess: source.refresh })
  const closed = rules.filter((port) => port.state === "closed")
  return (
    <PanelSection title="Ports">
      <div className="flex min-h-8 items-center justify-between gap-4">
        <p className="text-muted-foreground" role="status">
          {checking || check.isPending ? (
            "Checking. This can take a minute."
          ) : checked_at ? (
            <>
              {closed.length === 0 ? "All open. " : `${closed.length} closed. `}Checked{" "}
              <Time iso={checked_at} relative />.
            </>
          ) : (
            "Not checked yet"
          )}
        </p>
        <Button variant="outline" size="lg" disabled={check.isPending || !source.manage} onClick={() => check.mutate()}>
          {check.isPending ? "Checking…" : "Check again"}
        </Button>
      </div>
      {check.isError && (
        <p className="text-destructive">
          <ErrorMessage error={check.error} />
        </p>
      )}
      <ClosedPorts ports={server.ports} />
      <PortList ports={rules} checked checking={checking || check.isPending} />
    </PanelSection>
  )
}
