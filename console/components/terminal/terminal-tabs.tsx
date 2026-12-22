"use client"

import { CaretDownIcon, PlusIcon, WarningCircleIcon, XIcon } from "@phosphor-icons/react"
import { useQueries, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useEffect, useRef, useState } from "react"
import { idempotencyKey, useMachine, useWorkspace, type Machine } from "@/lib/api"
import { closeTerminal, startShell, terminalKeys, terminalQuery, type StartedShell } from "@/lib/terminal/queries"
import { cn } from "@/lib/utils"
import { ErrorMessage } from "@/components/error-reference"
import { isLimitReached, LimitReached } from "@/components/limit-reached"
import { canHostTerminal, MachineMenuContent } from "@/components/terminal/new-terminal"
import { Frame, TabHeader, TerminalPage, TopBar } from "@/components/terminal/terminal-page"
import { Button } from "@/components/ui/button"
import {
  ContextMenu,
  ContextMenuContent,
  ContextMenuItem,
  ContextMenuSeparator,
  ContextMenuTrigger,
} from "@/components/ui/context-menu"
import { Popover, PopoverTrigger } from "@/components/ui/popover"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

/** Height of the tab strip; the terminal frames below it subtract it and the bar above from the viewport (see Frame). */
const stripHeight = "2.25rem"
/** A finger held this long on "+" opens the machine menu, like a right click. */
const longPressMs = 500

type Target = { id: string; name: string }

type Tab = {
  key: string
  /** The terminal's id; "" while its shell is being started. */
  id: string
  /** What a tab opened here was started with; a tab opened by its address has none of these. */
  machine?: Target
  workspace?: string
  /** Idempotency key of the start: a repeated request is the same shell. */
  request?: string
  shell?: StartedShell
  error?: unknown
}

const openedTab = (id: string): Tab => ({ key: id, id })
const startingTab = (machine: Target, workspace: string): Tab => {
  const request = idempotencyKey()
  return { key: request, id: "", machine, workspace, request }
}

const chipId = (key: string) => `terminal-tab-${key}`
const panelId = (key: string) => `terminal-panel-${key}`

/**
 * Terminals as tabs on one page, like the Paperboat app's: the shown terminal's bar, a strip of the open terminals and a
 * "+" that starts another on the same machine (the arrow beside it, on any machine). The new tab and its terminal are
 * there at once and take keys; the shell joins them when the machine has started it. Every tab stays connected while
 * another is shown, so switching never reconnects. Closing a tab only leaves it; the shell keeps running (the power
 * button in its bar ends it).
 */
export function TerminalTabs({ id, start }: { id?: string; /** Opens with a new terminal on this machine. */ start?: { machine: string; workspace: string } }) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()?.id ?? "personal"
  const [tabs, setTabs] = useState<Tab[]>(() =>
    id ? [openedTab(id)] : start ? [startingTab({ id: start.machine, name: "" }, start.workspace)] : [],
  )
  const [active, setActive] = useState(tabs[0]?.key)
  const [header, setHeader] = useState<HTMLElement | null>(null)
  // Where the keyboard goes after a change of tab: the terminal, or the strip while it is walked with the keyboard.
  const [focus, setFocus] = useState<{ on: "tab" | "terminal" } | null>(null)
  // A link to another terminal while this page is open shows it as a tab too.
  const [routeId, setRouteId] = useState(id)
  if (id !== routeId) {
    setRouteId(id)
    const known = tabs.find((tab) => tab.id === id)
    if (id && !known) setTabs([...tabs, openedTab(id)])
    if (id) setActive(known?.key ?? id)
  }

  const shown = tabs.find((tab) => tab.key === active)
  // Only names and machines are read here; each terminal's page keeps its own session fresh.
  const sessions = useQueries({
    queries: tabs.map((tab) => ({ ...terminalQuery(tab.id), enabled: Boolean(tab.id), refetchInterval: false as const })),
  })
  const info = tabs.map((tab, index) => {
    const session = sessions[index].data
    const machine = tab.machine ?? (session && { id: session.target.machine_id, name: session.target.name })
    return { tab, machine, name: session?.name ?? tab.shell?.name ?? (tab.request ? "New terminal" : "Terminal") }
  })
  const here = info.find(({ tab }) => tab.key === active)?.machine
  const several = new Set(info.map(({ machine }) => machine?.id)).size > 1

  const launched = useRef(new Set<string>())
  const closed = useRef(new Set<string>())
  useEffect(() => {
    for (const { key, id: started, machine, request, error, workspace: startIn } of tabs) {
      if (started || error || !machine || !request || launched.current.has(request)) continue
      launched.current.add(request)
      const update = (change: Partial<Tab>) => setTabs((now) => now.map((tab) => (tab.key === key ? { ...tab, ...change } : tab)))
      startShell(machine.id, startIn ?? "personal", request).then(
        (shell) => {
          void queryClient.invalidateQueries({ queryKey: terminalKeys.list })
          // Closed before it had a shell: nobody has seen this one, so it is not left running.
          if (closed.current.has(key)) void closeTerminal(machine.id, shell.id).catch(() => undefined)
          else update({ id: shell.id, shell })
        },
        (reason: unknown) => update({ error: reason }),
      )
    }
  }, [tabs, queryClient])

  // The address follows the shown tab, so a reload or a shared link opens that terminal.
  useEffect(() => {
    const path = shown?.id && `/terminals/${encodeURIComponent(shown.id)}`
    if (path && window.location.pathname !== path) window.history.replaceState(null, "", path)
  }, [shown?.id])

  useEffect(() => {
    if (!active) return
    const chip = document.getElementById(chipId(active))
    // The whole tab, with its close button.
    chip?.parentElement?.scrollIntoView({ block: "nearest", inline: "nearest" })
    if (focus?.on === "tab") chip?.focus()
    // On a touch screen focus would bring up the keyboard; there a tap on the terminal asks for it.
    else if (focus && !matchMedia("(pointer: coarse)").matches)
      document.getElementById(panelId(active))?.querySelector<HTMLElement>(".terminal-host textarea")?.focus()
  }, [active, focus])

  const select = (key: string, on: "tab" | "terminal") => {
    setActive(key)
    setFocus({ on })
  }
  const add = (machine: Target, startIn = workspace) => {
    const tab = startingTab(machine, startIn)
    setTabs((now) => [...now, tab])
    select(tab.key, "terminal")
  }
  const close = (key: string, on: "tab" | "terminal") => {
    if (tabs.length < 2) return
    const at = tabs.findIndex((tab) => tab.key === key)
    const rest = tabs.filter((tab) => tab.key !== key)
    closed.current.add(key)
    setTabs(rest)
    if (key === active) select(rest[Math.min(at, rest.length - 1)].key, on)
    else setFocus({ on })
  }
  const closeOthers = (key: string) => {
    for (const tab of tabs) if (tab.key !== key) closed.current.add(tab.key)
    setTabs(tabs.filter((tab) => tab.key === key))
    select(key, "terminal")
  }
  const retry = (key: string) =>
    setTabs((now) => now.map((tab) => (tab.key === key ? { ...tab, request: idempotencyKey(), error: undefined } : tab)))

  if (!tabs.length) {
    return (
      <Frame>
        <TopBar />
        <Problem title="No machine chosen" detail="Start a terminal from Terminals." />
      </Frame>
    )
  }
  return (
    <div
      className="flex h-svh flex-col bg-background"
      style={{ "--terminal-tabs": `calc(var(--header-height) + ${stripHeight})` } as React.CSSProperties}
    >
      {/* The shown terminal's bar comes here (see TopBar). */}
      <div ref={setHeader} className="h-(--header-height) shrink-0" />
      <div className="flex shrink-0 items-center gap-1 border-b border-divider px-2" style={{ height: stripHeight }}>
        <div role="tablist" aria-label="Terminals" className="no-scrollbar flex min-w-0 items-center gap-1 overflow-x-auto">
          {info.map(({ tab, machine, name }, index) => (
            <TabChip
              key={tab.key}
              tabKey={tab.key}
              name={name}
              machine={machine}
              showMachine={several}
              selected={tab.key === active}
              closable={tabs.length > 1}
              onSelect={() => select(tab.key, "terminal")}
              onClose={(on) => close(tab.key, on)}
              onCloseOthers={() => closeOthers(tab.key)}
              onNew={machine && (() => add(machine, tab.workspace))}
              onStep={(to) => {
                const next = to === "first" ? 0 : to === "last" ? -1 : (index + to) % tabs.length
                select(tabs.at(next)!.key, "tab")
              }}
            />
          ))}
        </div>
        <NewTab here={here} onNew={(machine) => add(machine, machine.id === here?.id ? shown?.workspace : undefined)} />
      </div>
      <div className="relative min-h-0 flex-1">
        {tabs.map((tab) => (
          // Hidden tabs keep their size and connection; `inert` also takes them out of the tab order.
          <div
            key={tab.key}
            id={panelId(tab.key)}
            role="tabpanel"
            aria-labelledby={chipId(tab.key)}
            className={cn("absolute inset-0", tab.key !== active && "invisible")}
            inert={tab.key !== active}
          >
            <TabHeader value={{ slot: header, shown: tab.key === active }}>
              {tab.error ? (
                <StartFailed machine={tab.machine} error={tab.error} onRetry={() => retry(tab.key)} />
              ) : (
                <TerminalPage
                  id={tab.id}
                  machine={tab.machine}
                  shell={tab.shell}
                  active={tab.key === active}
                  onEnded={tabs.length > 1 ? () => close(tab.key, "terminal") : undefined}
                />
              )}
            </TabHeader>
          </div>
        ))}
      </div>
    </div>
  )
}

/**
 * One tab. The arrow keys, Home and End walk the strip, Delete closes; right click, a long press or the keyboard's menu
 * key opens its actions. Its width is fixed, so a name that arrives later moves nothing.
 */
function TabChip({
  tabKey,
  name,
  machine,
  showMachine,
  selected,
  closable,
  onSelect,
  onClose,
  onCloseOthers,
  onNew,
  onStep,
}: {
  tabKey: string
  name: string
  machine?: Target
  /** The open tabs are on more than one machine. */
  showMachine: boolean
  selected: boolean
  closable: boolean
  onSelect: () => void
  onClose: (focus: "tab" | "terminal") => void
  onCloseOthers: () => void
  onNew?: () => void
  onStep: (to: 1 | -1 | "first" | "last") => void
}) {
  const steps: Record<string, 1 | -1 | "first" | "last"> = { ArrowRight: 1, ArrowLeft: -1, Home: "first", End: "last" }
  // An action chosen from the menu decides where focus goes; leaving the menu returns it to the tab.
  const chosen = useRef(false)
  const choose = (action: () => void) => () => {
    chosen.current = true
    action()
  }
  return (
    <ContextMenu>
      <ContextMenuTrigger
        role="presentation"
        className={cn(
          "flex h-7 w-44 shrink-0 items-center sm:w-56 rounded-md text-sm text-muted-foreground transition-colors hover:text-foreground",
          selected && "bg-accent text-foreground",
        )}
        // The middle button closes a tab, as in a browser.
        onAuxClick={(event) => event.button === 1 && closable && onClose("terminal")}
      >
        <button
          type="button"
          role="tab"
          id={chipId(tabKey)}
          aria-selected={selected}
          aria-controls={panelId(tabKey)}
          tabIndex={selected ? 0 : -1}
          title={showMachine && machine ? `${name} on ${machine.name}` : name}
          onClick={onSelect}
          onKeyDown={(event) => {
            if (event.key === "Delete" && closable) onClose("tab")
            else if (event.key in steps) onStep(steps[event.key])
            else return
            event.preventDefault()
          }}
          className="flex h-full min-w-0 flex-1 items-center gap-1.5 rounded-md px-2.5 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring/30 focus-visible:ring-inset"
        >
          <span className="truncate">{name}</span>
          {showMachine && machine && <span className="min-w-0 flex-1 truncate text-xs text-muted-foreground">{machine.name}</span>}
        </button>
        {closable && (
          <button
            type="button"
            // The keyboard closes with Delete on the tab itself.
            tabIndex={-1}
            aria-label={`Close ${name} tab`}
            onClick={() => onClose("terminal")}
            className="mr-1 rounded-sm p-1 text-muted-foreground outline-none hover:bg-foreground/10 hover:text-foreground"
          >
            <XIcon className="size-3" />
          </button>
        )}
      </ContextMenuTrigger>
      <ContextMenuContent
        className="max-w-72"
        finalFocus={() => {
          const acted = chosen.current
          chosen.current = false
          return acted ? false : document.getElementById(chipId(tabKey))
        }}
      >
        <ContextMenuItem disabled={!onNew} onClick={onNew && choose(onNew)}>
          <PlusIcon />
          <span className="truncate">New terminal{machine?.name && ` on ${machine.name}`}</span>
        </ContextMenuItem>
        <ContextMenuSeparator />
        <ContextMenuItem disabled={!closable} onClick={choose(() => onClose("terminal"))}>
          <XIcon />
          Close tab
        </ContextMenuItem>
        <ContextMenuItem inset disabled={!closable} onClick={choose(onCloseOthers)}>
          Close other tabs
        </ContextMenuItem>
      </ContextMenuContent>
    </ContextMenu>
  )
}

/** "+" for the shown terminal's machine, and the menu of all machines beside it. */
function NewTab({ here, onNew }: { here?: Target; onNew: (machine: Target) => void }) {
  const [open, setOpen] = useState(false)
  const { data: machine, isError } = useMachine(here?.id)
  // Someone else's terminal, or a machine that went offline: "+" asks for a machine instead.
  const blocked = !here || isError || (machine && !canHostTerminal(machine))
  const chosen = useRef(false)
  const press = useRef<{ timer: number; held: boolean }>({ timer: 0, held: false })
  const endPress = (event: React.TouchEvent) => {
    window.clearTimeout(press.current.timer)
    // The tap that ends a long press must not start a terminal as well.
    if (press.current.held) event.preventDefault()
    press.current.held = false
  }
  const label = blocked ? "New terminal" : `New terminal on ${here.name || machine?.alias || "this machine"}`

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <div className="flex shrink-0 items-center">
        <Tooltip>
          <TooltipTrigger
            render={
              <Button
                size="icon-sm"
                variant="ghost"
                aria-label="New terminal"
                className="touch-manipulation text-muted-foreground select-none hover:text-foreground"
                onClick={() => (blocked ? setOpen(true) : onNew({ id: here.id, name: here.name || machine?.alias || "" }))}
                onContextMenu={(event) => {
                  event.preventDefault()
                  setOpen(true)
                }}
                onTouchStart={() => {
                  press.current = {
                    held: false,
                    timer: window.setTimeout(() => {
                      press.current.held = true
                      setOpen(true)
                    }, longPressMs),
                  }
                }}
                onTouchMove={() => window.clearTimeout(press.current.timer)}
                onTouchEnd={endPress}
                onTouchCancel={endPress}
              />
            }
          >
            <PlusIcon />
          </TooltipTrigger>
          <TooltipContent side="bottom">{label}</TooltipContent>
        </Tooltip>
        <PopoverTrigger
          render={
            <Button
              size="icon-sm"
              variant="ghost"
              aria-label="Choose a machine"
              className="w-5 text-muted-foreground hover:text-foreground"
            />
          }
        >
          <CaretDownIcon className="size-3" />
        </PopoverTrigger>
      </div>
      <MachineMenuContent
        open={open}
        current={here?.id}
        // The new terminal takes the focus; leaving the menu returns it to the arrow.
        finalFocus={() => {
          const acted = chosen.current
          chosen.current = false
          return !acted
        }}
        onChoose={(choice: Machine) => {
          chosen.current = true
          setOpen(false)
          onNew({ id: choice.id, name: choice.alias })
        }}
      />
    </Popover>
  )
}

function StartFailed({ machine, error, onRetry }: { machine?: Target; error: unknown; onRetry: () => void }) {
  const { data } = useMachine(machine?.id)
  const title = `Couldn’t start a shell on ${machine?.name || data?.alias || "your machine"}`
  return (
    <Frame>
      <TopBar>
        <span className="text-sm text-muted-foreground">New terminal</span>
      </TopBar>
      {isLimitReached(error) ? (
        <main className="flex flex-1 flex-col items-center justify-center gap-3 p-8 text-center">
          <p className="font-medium">{title}</p>
          <LimitReached error={error} />
        </main>
      ) : (
        <Problem title={title} detail={<ErrorMessage error={error} />} retry={onRetry} />
      )}
    </Frame>
  )
}

function Problem({ title, detail, retry }: { title: string; detail: React.ReactNode; retry?: () => void }) {
  return (
    <main className="flex flex-1 flex-col items-center justify-center gap-2 p-8 text-center">
      <WarningCircleIcon className="size-6 text-muted-foreground" />
      <p className="font-medium">{title}</p>
      <p className="max-w-sm text-sm text-muted-foreground">{detail}</p>
      <div className="mt-2 flex gap-2">
        {retry && <Button onClick={retry}>Try again</Button>}
        <Button variant="secondary" nativeButton={false} render={<Link href="/terminals" />}>
          All terminals
        </Button>
      </div>
    </main>
  )
}
