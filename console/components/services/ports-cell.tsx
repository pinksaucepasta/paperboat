"use client"

import { PlusIcon, XIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { changePorts, portEntries, validPort, type Service } from "@/lib/services"
import { errorToast } from "@/components/error-reference"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"

/** A port as a chip; `onRemove` is left out where it can't be removed one port at a time. */
export function PortChip({ label, onRemove }: { label: string; onRemove?: () => void }) {
  return (
    <span className="inline-flex items-center gap-1 rounded-md bg-surface py-0.5 pr-1 pl-2 font-mono text-code">
      {label}
      {onRemove ? (
        <button
          type="button"
          aria-label={`Remove port ${label}`}
          onClick={onRemove}
          className="rounded-sm text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30"
        >
          <XIcon className="size-3" />
        </button>
      ) : (
        <span className="w-1" />
      )}
    </span>
  )
}

/**
 * A service's ports in its table row: a port service's one port; for a host, the ports it has as chips, "Checking
 * ports…" while its machine tries the common ones, and, with none, what to do. Managers add and remove ports here.
 */
export function PortsCell({ service }: { service: Service }) {
  const queryClient = useQueryClient()
  const [adding, setAdding] = useState(false)
  const [text, setText] = useState("")
  const port = Number(text)
  const change = useMutation({
    mutationFn: (next: { add_ports: number[] } | { remove_ports: number[] }) => changePorts(service.id, next),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ["services"] })
      setAdding(false)
      setText("")
    },
    onError: (error) => errorToast("Couldn’t change the ports", error),
  })
  if (service.kind === "port") return <span className="font-mono text-code">{service.port}</span>
  if (service.kind === "subnet") return null

  const entries = portEntries(service.ports)
  const manage = service.can_manage
  const addButton = (
    <Button variant="ghost" size="sm" onClick={() => setAdding(true)} className="text-muted-foreground">
      <PlusIcon data-icon="inline-start" />
      Add port
    </Button>
  )
  return (
    <div className="flex flex-wrap items-center gap-1 py-1">
      {entries.map((entry) => (
        <PortChip
          key={entry}
          label={entry}
          // A range set from the command line is removed there; one request names single ports.
          onRemove={manage && validPort(Number(entry)) ? () => change.mutate({ remove_ports: [Number(entry)] }) : undefined}
        />
      ))}
      {service.ports_checking && <span className="text-xs text-muted-foreground">Checking ports…</span>}
      {!entries.length && !service.ports_checking && (
        <span className="text-xs text-muted-foreground">
          No ports yet. Add the port this service uses.
        </span>
      )}
      {manage &&
        (adding ? (
          <form
            className="flex items-center gap-1"
            onSubmit={(event) => {
              event.preventDefault()
              if (validPort(port)) change.mutate({ add_ports: [port] })
            }}
          >
            <Input
              autoFocus
              aria-label={`Port to add to ${service.name}`}
              aria-invalid={Boolean(text) && !validPort(port)}
              inputMode="numeric"
              placeholder="8096"
              value={text}
              onChange={(event) => setText(event.target.value)}
              onKeyDown={(event) => event.key === "Escape" && setAdding(false)}
              autoComplete="off"
              className="h-7 w-20 font-mono"
            />
            <Button type="submit" size="sm" variant="outline" disabled={!validPort(port) || change.isPending}>
              Add
            </Button>
          </form>
        ) : (
          addButton
        ))}
    </div>
  )
}
