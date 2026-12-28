"use client"

import { useQueries } from "@tanstack/react-query"
import { useApiQuery } from "@/lib/api"
import { type LiveItem, type NewAddress, type TunnelChanges } from "@/lib/network"
import { domainsQuery, tunnelsPageQuery } from "@/lib/tunnels"
import { State } from "@/components/domains/domain-list"
import { domainStates } from "@/components/tunnels/tunnel-hostnames"
import { Button } from "@/components/button"
import { ErrorMessage } from "@/components/error-reference"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { Skeleton } from "@/components/ui/skeleton"
import { useShellState } from "@/lib/use-shell-state"

/*
 * Changing between Paperboat's regions and your own previews what happens to tunnels first, refuses while
 * tunnels run (409 tunnels_running) and names them, then shows new addresses and domain state after the change.
 */

export const CONFIRM_SWITCH = "switch regions"

/** Preview before switching between global/Paperboat nodes and own nodes. */
export function SwitchPreview({
  preview,
  loading,
  error,
  toOwnServers,
}: {
  preview: TunnelChanges | undefined
  loading: boolean
  error: unknown
  toOwnServers: boolean
}) {
  if (loading) return <Skeleton className="h-12 w-full" />
  if (error)
    return (
      <p className="text-sm text-destructive">
        <ErrorMessage error={error} />
      </p>
    )
  const addresses = preview?.new_addresses ?? []
  const needDomain = toOwnServers ? (preview?.need_domain ?? []) : []
  if (!toOwnServers && addresses.length === 0) return null
  return (
    <div className="flex flex-col gap-3 text-sm">
      {toOwnServers && (
        <p className="text-muted-foreground">
          On your own nodes, a TCP or UDP tunnel uses &lt;region&gt;.&lt;own domain&gt;:&lt;port&gt; when that domain is
          set up, else the node&apos;s IP address and port.
        </p>
      )}
      {addresses.length > 0 && (
        <div className="flex flex-col gap-1.5">
          <p className="font-medium">TCP and UDP tunnels that get a new address</p>
          <ul className="flex flex-col gap-1.5" aria-label="Tunnels that get a new address">
            {addresses.map((item) => (
              <li key={`${item.id}:${item.protocol}:${item.old_address ?? ""}`} className="flex flex-col gap-0.5">
                <div className="flex items-baseline gap-2">
                  <span className="min-w-0 truncate font-medium">{item.name}</span>
                  <span className="ml-auto shrink-0 text-xs text-muted-foreground uppercase">{item.protocol}</span>
                </div>
                <p className="text-xs break-all text-muted-foreground">
                  {item.old_address ? `${item.old_address}, ` : ""}
                  from {item.old_region} to {item.new_region}
                </p>
              </li>
            ))}
          </ul>
          <p className="text-muted-foreground">The new address is only known after you switch.</p>
        </div>
      )}
      {needDomain.length > 0 && (
        <div className="flex flex-col gap-1.5">
          <p className="font-medium">Web tunnels that need your own domain</p>
          <ul className="flex flex-col gap-1" aria-label="Web tunnels that need your own domain">
            {needDomain.map((item) => (
              <li key={item.id} className="truncate font-medium">
                {item.name}
              </li>
            ))}
          </ul>
          <p className="text-muted-foreground">
            They stop being reachable until you add a domain of your own. They work again after switching back.
          </p>
        </div>
      )}
    </div>
  )
}

/** What the server named as running: each with what stopping does to it. */
function LiveList({ items, count }: { items: LiveItem[]; count: number }) {
  return (
    <ul className="flex flex-col gap-1.5 text-sm" aria-label="Running on the current regions">
      {items.map((item) => (
        <li key={item.id} className="flex items-baseline gap-2">
          <span className="min-w-0 truncate font-medium">{item.name}</span>
          <span className="ml-auto shrink-0 text-muted-foreground">{item.temporary ? "ends" : "is paused"}</span>
        </li>
      ))}
      {count > items.length && (
        <li className="text-muted-foreground">and {count - items.length} more, stopped the same way</li>
      )}
    </ul>
  )
}

/** The refusal's follow-up: what is running, and "Stop these and switch" behind a typed confirmation. */
export function StopAndSwitch({
  items,
  count,
  pending,
  onConfirm,
}: {
  items: LiveItem[]
  count: number
  pending: boolean
  onConfirm: () => void
}) {
  const [typed, setTyped] = useShellState("network/switch-edges.tsx:typed", "")
  const confirmed = typed.trim() === CONFIRM_SWITCH
  return (
    <form
      className="flex flex-col gap-3"
      onSubmit={(event) => {
        event.preventDefault()
        if (confirmed && !pending) onConfirm()
      }}
    >
      <p className="text-sm">These are running on the current regions and have to stop before you switch:</p>
      <LiveList items={items} count={count} />
      <p className="text-sm text-muted-foreground">
        Resume the paused ones after the switch. Create the ended ones again.
      </p>
      <Field className="gap-1.5">
        <FieldLabel htmlFor="confirm-switch" className="font-normal text-muted-foreground">
          Type <span className="font-mono font-medium text-foreground">{CONFIRM_SWITCH}</span> to confirm
        </FieldLabel>
        <Input
          id="confirm-switch"
          value={typed}
          onChange={(event) => setTyped(event.target.value)}
          autoComplete="off"
          spellCheck={false}
        />
      </Field>
      <Button type="submit" variant="destructive" size="lg" disabled={!confirmed || pending}>
        {pending ? "Stopping and switching…" : "Stop these and switch"}
      </Button>
    </form>
  )
}

/** Tunnels past the first ten are on their own pages; the cutover list stays short. */
const listed = 10

/**
 * After the regions changed: what to start again, and per hostname of the workspace's tunnels whether its DNS
 * and certificate are ready (the workspace's DNS target stays the same; Paperboat updates what it resolves to).
 */
export function SwitchedEdges({
  workspace,
  stopped,
  newAddresses,
  toOwnServers,
  onClose,
}: {
  workspace: string
  stopped: LiveItem[]
  newAddresses: NewAddress[]
  toOwnServers: boolean
  onClose: () => void
}) {
  const tunnels = useApiQuery(tunnelsPageQuery({ workspace, q: "", page: 1 }))
  const shown = (tunnels.data?.items ?? []).slice(0, listed)
  const domains = useQueries({ queries: shown.map((tunnel) => domainsQuery(tunnel.id)) })
  const rows = shown.flatMap((tunnel, index) =>
    (domains[index]?.data ?? []).map((domain) => ({ tunnel: tunnel.name, ...domain })),
  )
  const settled =
    rows.length > 0 && rows.every((row) => domainStates[row.state].tone === "ok" && !row.certificate.failure)
  return (
    <div className="flex flex-col gap-4">
      {(stopped.length > 0 || toOwnServers) && (
        <p className="text-sm">
          {stopped.length > 0 && "Resume the paused tunnels and create the ended ones again."}
          {stopped.length > 0 && toOwnServers && " "}
          {toOwnServers && "On your own nodes, web tunnels need your own domain."}
        </p>
      )}
      {newAddresses.length > 0 && (
        <div className="flex flex-col gap-2">
          <p className="text-sm font-medium">New tunnel addresses</p>
          <ul className="flex flex-col gap-1.5 text-sm" aria-label="New tunnel addresses">
            {newAddresses.map((item) => (
              <li key={`${item.id}:${item.protocol}:${item.old_address ?? ""}`} className="flex flex-col gap-0.5">
                <div className="flex items-baseline gap-2">
                  <span className="min-w-0 truncate font-medium">{item.name}</span>
                  <span className="ml-auto shrink-0 text-xs text-muted-foreground uppercase">{item.protocol}</span>
                </div>
                <p className="text-xs break-all text-muted-foreground">
                  {item.new_address ? (
                    <span className="font-mono text-foreground">{item.new_address}</span>
                  ) : (
                    "The address appears once the node's address is checked."
                  )}
                  {` (from ${item.old_region} to ${item.new_region})`}
                </p>
              </li>
            ))}
          </ul>
        </div>
      )}
      {rows.length > 0 && (
        <div className="flex flex-col gap-2">
          <p className="text-sm font-medium">Your domains on the new regions</p>
          <ul className="flex flex-col gap-1.5" aria-label="Domains on the new regions">
            {rows.map((row) => (
              <li key={row.id} className="flex items-center gap-2 text-sm">
                <span className="min-w-0 truncate font-medium">{row.hostname}</span>
                <span className="shrink-0 text-muted-foreground">{row.tunnel}</span>
                <span className="ml-auto">
                  <State {...domainStates[row.state]} />
                </span>
              </li>
            ))}
          </ul>
          {!settled && (
            <p className="text-sm text-muted-foreground">
              Your DNS records stay the same. Paperboat updates where they point on its own and checks again.
            </p>
          )}
        </div>
      )}
      <Button variant="secondary" size="lg" onClick={onClose}>
        Done
      </Button>
    </div>
  )
}
