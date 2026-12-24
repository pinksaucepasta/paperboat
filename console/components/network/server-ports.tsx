"use client"

import { CheckIcon, CircleNotchIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { checkPorts, closedPorts, refreshNetwork, ufwLine, type scopeOf, type Server, type ServerPort } from "@/lib/network"
import { CommandBlock } from "@/components/command-block"
import { ErrorMessage } from "@/components/error-reference"
import { PanelSection } from "@/components/services/panel-section"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"

const uses: Record<ServerPort["use"], string> = {
  pairing: "Paperboat reaches the node",
  https: "Tunnels in a browser",
  http3: "Tunnels in a browser, faster",
  http: "Sends http:// to https://",
  carrier: "Your computers’ tunnels",
  tcp_tunnels: "TCP tunnels",
  udp_tunnels: "UDP tunnels",
  relay: "Your computers’ relay",
  relay_address: "Finds direct connections",
  relay_web: "Relay, where only 443 gets out",
}

/** "TCP 7272" */
const portName = (port: ServerPort) => `${port.protocol.toUpperCase()} ${port.ports}`

const listed = (names: string[]) =>
  names.length < 2 ? names.join("") : `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`

/** What a server's firewall must let in, and with `checked` what the last look from outside saw. */
export function PortTable({
  ports,
  checked,
  checking,
}: {
  ports: ServerPort[]
  checked?: boolean
  checking?: boolean
}) {
  // Columns size by their content on a desktop, so "Closed: open TCP 7272" stays on one line.
  return (
    <table className="w-full table-fixed text-sm sm:table-auto" data-ports>
      <colgroup>
        <col />
        <col className="hidden sm:table-column" />
        <col className={checked ? "w-28 sm:w-auto" : "w-20 sm:w-auto"} />
      </colgroup>
      <thead className="border-b border-divider text-left text-xs text-muted-foreground">
        <tr className="[&>th]:h-8 [&>th]:pr-3 [&>th]:font-normal">
          <th>Port</th>
          <th className="hidden sm:table-cell">For</th>
          <th>{checked ? "From outside" : "Needed"}</th>
        </tr>
      </thead>
      <tbody className="divide-y divide-divider border-b border-divider">
        {ports.map((port) => {
          // "optional" is said only where it matters: a port that is not open.
          const use = `${uses[port.use]}${checked && port.optional && port.state !== "open" ? ", optional" : ""}`
          return (
            <tr key={portName(port)} className="[&>td]:py-1 [&>td]:pr-3 [&>td]:align-top" data-port={portName(port)}>
              <td>
                <span className="font-mono text-code whitespace-nowrap">{portName(port)}</span>
                <span className="block text-xs text-muted-foreground sm:hidden">{use}</span>
              </td>
              <td className="hidden text-muted-foreground sm:table-cell">{use}</td>
              <td>
                {!checked ? (
                  <span className="text-muted-foreground">{port.optional ? "Optional" : "Yes"}</span>
                ) : port.state === "open" ? (
                  <span className="flex items-center gap-1.5">
                    <CheckIcon weight="bold" className="size-3.5 text-success" />
                    Open
                  </span>
                ) : port.state === "closed" ? (
                  <span
                    className={cn("sm:whitespace-nowrap", port.optional ? "text-muted-foreground" : "text-destructive")}
                  >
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
            </tr>
          )
        })}
      </tbody>
    </table>
  )
}

/** A server's ports as the last check from outside saw them, who has to open the closed ones, and Check again. */
export function ServerPortsSection({ scope, server, manage }: { scope: ReturnType<typeof scopeOf>; server: Server; manage: boolean }) {
  const queryClient = useQueryClient()
  const { rules, checked_at, checking, firewall } = server.ports
  const check = useMutation({
    mutationFn: () => checkPorts(scope, server),
    onSuccess: () => refreshNetwork(queryClient),
  })
  const closed = rules.filter((port) => port.state === "closed")
  const names = listed(closed.map(portName))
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
        <Button variant="secondary" size="lg" disabled={check.isPending || !manage} onClick={() => check.mutate()}>
          Check again
        </Button>
      </div>
      {check.isError && (
        <p className="text-destructive">
          <ErrorMessage error={check.error} />
        </p>
      )}
      {closed.length > 0 && (
        <div className="flex flex-col gap-2" data-closed>
          <p>
            {firewall
              ? `This node’s own firewall (${firewall}) blocks ${names}. Run this on the node:`
              : `This node lets ${names} in, so your cloud provider’s firewall blocks ${closed.length > 1 ? "them" : "it"}. Allow ${closed.length > 1 ? "them" : "it"} there from any address (security group or firewall rules).`}
          </p>
          {firewall && <CommandBlock command={firewall === "ufw" ? ufwLine(closed) : "sudo pbh install"} />}
          {closedPorts(rules).length === 0 && (
            <p className="text-muted-foreground">
              Optional: the server works without {closed.length > 1 ? "them" : "it"}.
            </p>
          )}
        </div>
      )}
      <PortTable ports={rules} checked checking={checking || check.isPending} />
    </PanelSection>
  )
}
