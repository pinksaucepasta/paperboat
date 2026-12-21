"use client"

import { PlusIcon, XIcon } from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { useApiQuery, useWorkspace } from "@/lib/api"
import { startShell, terminalKeys, terminalQuery } from "@/lib/terminal/queries"
import { cn } from "@/lib/utils"
import { errorToastOf } from "@/components/error-reference"
import { TerminalPage } from "@/components/terminal/terminal-page"
import { Button } from "@/components/ui/button"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

/** Height of the tab strip; the terminal frames below it subtract it from the viewport (see Frame). */
const stripHeight = "2.25rem"

/**
 * The terminals of one machine as tabs on one page, like the Paperboat app's: a strip of the open terminals and a "+"
 * that starts another on the same machine. Every tab stays connected while another is shown, so switching never
 * reconnects. Closing a tab only leaves it; the shell keeps running (the power button in its bar ends it).
 */
export function TerminalTabs({ id }: { id: string }) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const [tabs, setTabs] = useState([id])
  const [active, setActive] = useState(id)
  const [starting, setStarting] = useState(false)
  // A link to another terminal while this page is open shows it as a tab too.
  const [routeId, setRouteId] = useState(id)
  if (id !== routeId) {
    setRouteId(id)
    setTabs(tabs.includes(id) ? tabs : [...tabs, id])
    setActive(id)
  }
  const machineId = useApiQuery(terminalQuery(active)).data?.target.machine_id

  // The address follows the shown tab, so a reload or a shared link opens that terminal.
  const select = (next: string) => {
    setActive(next)
    window.history.replaceState(null, "", `/terminals/${encodeURIComponent(next)}`)
  }
  const add = async () => {
    if (!machineId || starting) return
    setStarting(true)
    try {
      const started = await startShell(machineId, workspace?.id ?? "personal")
      void queryClient.invalidateQueries({ queryKey: terminalKeys.list })
      setTabs((current) => [...current, started.id])
      select(started.id)
    } catch (error) {
      errorToastOf(error)
    } finally {
      setStarting(false)
    }
  }
  const close = (tab: string) => {
    const at = tabs.indexOf(tab)
    const rest = tabs.filter((entry) => entry !== tab)
    setTabs(rest)
    if (tab === active) select(rest[Math.min(at, rest.length - 1)])
  }

  return (
    <div className="flex h-svh flex-col bg-background" style={{ "--terminal-tabs": stripHeight } as React.CSSProperties}>
      <nav
        role="tablist"
        aria-label="Terminals"
        className="no-scrollbar flex shrink-0 items-center gap-1 overflow-x-auto border-b border-divider px-2"
        style={{ height: stripHeight }}
      >
        {tabs.map((tab, index) => (
          <TabChip
            key={tab}
            id={tab}
            selected={tab === active}
            closable={tabs.length > 1}
            onSelect={() => select(tab)}
            onClose={() => close(tab)}
            onStep={(step) => select(tabs[(index + step + tabs.length) % tabs.length])}
          />
        ))}
        <Tooltip>
          <TooltipTrigger
            render={
              <Button
                size="icon-sm"
                variant="ghost"
                aria-label="New terminal"
                disabled={!machineId || starting}
                onClick={() => void add()}
                className="shrink-0 text-muted-foreground hover:text-foreground"
              />
            }
          >
            <PlusIcon />
          </TooltipTrigger>
          <TooltipContent side="bottom">New terminal</TooltipContent>
        </Tooltip>
      </nav>
      <div className="relative min-h-0 flex-1">
        {tabs.map((tab) => (
          // Hidden tabs keep their size and connection; `inert` also takes them out of the tab order.
          <div key={tab} role="tabpanel" className={cn("absolute inset-0", tab !== active && "invisible")} inert={tab !== active}>
            <TerminalPage id={tab} active={tab === active} />
          </div>
        ))}
      </div>
    </div>
  )
}

function TabChip({
  id,
  selected,
  closable,
  onSelect,
  onClose,
  onStep,
}: {
  id: string
  selected: boolean
  closable: boolean
  onSelect: () => void
  onClose: () => void
  /** Arrow keys move to the next (+1) or previous (-1) tab. */
  onStep: (step: number) => void
}) {
  const name = useApiQuery(terminalQuery(id)).data?.name
  return (
    <span
      className={cn(
        "flex h-7 max-w-48 shrink-0 items-center rounded-md text-sm text-muted-foreground transition-colors hover:text-foreground",
        selected && "bg-accent text-foreground",
      )}
    >
      <button
        type="button"
        role="tab"
        aria-selected={selected}
        tabIndex={selected ? 0 : -1}
        onClick={onSelect}
        onKeyDown={(event) => {
          if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") return
          event.preventDefault()
          onStep(event.key === "ArrowRight" ? 1 : -1)
        }}
        className={cn("min-w-0 truncate rounded-md px-2.5 outline-none focus-visible:ring-2 focus-visible:ring-ring/30", !closable && "h-full")}
      >
        {name ?? "Terminal"}
      </button>
      {closable && (
        <button
          type="button"
          aria-label={`Close ${name ?? "terminal"} tab`}
          onClick={onClose}
          className="mr-1 rounded-sm p-0.5 text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30"
        >
          <XIcon className="size-3" />
        </button>
      )}
    </span>
  )
}
