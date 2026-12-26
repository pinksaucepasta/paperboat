"use client"

import { useQueries, useQueryClient } from "@tanstack/react-query"
import { useEffect, useEffectEvent, useRef, useState } from "react"
import { ApiError, idempotencyKey, useMachine, useWorkspace } from "@/lib/api"
import {
  dropPane,
  dropTab,
  moveTab,
  neighbour,
  paneIds,
  paneShortcut,
  paneToTab,
  withSizes,
  type Direction,
  type PaneShortcut,
  type Side,
} from "@/lib/terminal/panes"
import { closeTerminal, startShell, terminalKeys, terminalQuery } from "@/lib/terminal/queries"
import { terminalCanAttach } from "@/lib/terminal/use-terminal-connection"
import { canHostTerminal } from "@/components/terminal/new-terminal"
import type { Dragged } from "@/components/terminal/drag"
import { useNarrow } from "@/components/terminal/pane-layout"
import {
  addTab,
  closePane,
  closeTabs,
  initialOpen,
  remember,
  selectPane,
  showTerminal,
  splitTab,
  startingPane,
  updatePane,
  updateTab,
  type Open,
  type Pane,
  type Target,
} from "@/components/terminal/pane-state"

export const chipId = (key: string) => `terminal-tab-${key}`
export const panelId = (key: string) => `terminal-panel-${key}`

const textarea = ".terminal-host textarea"

/**
 * The terminal page's tabs and panes: what is open, what this browser remembers of it, the shells being started, the
 * address, the keyboard and the shortcuts.
 */
export function useTerminals(
  id: string | undefined,
  start: { machine: string; workspace: string } | undefined,
  layout: string | undefined,
) {
  const workspace = useWorkspace()?.id ?? "personal"
  const [storeKey] = useState(layout)
  const [open, setOpen] = useState(() => initialOpen(storeKey, id, start))
  // Where the keyboard goes after a change: the terminal, or the strip while it is walked with the keyboard.
  const [focus, setFocus] = useState<{ on: "tab" | "terminal" } | null>(null)
  // A link to another terminal while this page is open shows it too.
  const [routeId, setRouteId] = useState(id)
  if (id !== routeId) {
    setRouteId(id)
    if (id) setOpen(showTerminal(open, id))
  }

  // Only names and machines are read here; each terminal's page keeps its own session fresh.
  const sessions = useQueries({
    queries: open.panes.map((pane) => ({
      ...terminalQuery(pane.id),
      enabled: Boolean(pane.id),
      refetchInterval: false as const,
    })),
  })
  const checked = dropEnded(open, sessions)
  if (checked !== open) {
    setOpen(checked)
    if (checked.panes.length < open.panes.length) setFocus({ on: "terminal" })
  }

  const info = new Map(
    open.panes.map((pane, index) => {
      const session = sessions[index]?.data
      const machine: Target | undefined =
        pane.machine ?? (session && { id: session.target.machine_id, name: session.target.name })
      const name = session?.name ?? pane.shell?.name ?? (pane.request ? "New terminal" : "Terminal")
      return [pane.key, { pane, machine, name, named: session?.named }]
    }),
  )
  const tab = open.tabs.find((one) => one.key === open.active)
  const shown = tab && info.get(tab.pane)
  const here = shown?.machine
  const { data: machine, isError } = useMachine(here?.id)
  // Someone else's terminal, or a machine that went offline: nothing new starts there.
  const blocked = !here || isError || (!!machine && !canHostTerminal(machine))
  const target = here && { id: here.id, name: here.name || machine?.alias || "" }

  const { abandon, retry } = useShellStarts(open.panes, setOpen)
  const narrow = useNarrow()

  // The address follows the pane with the keyboard, so a reload or a shared link opens that terminal.
  const shownId = shown?.pane.id
  useEffect(() => {
    const path = shownId && `/terminals/${encodeURIComponent(shownId)}`
    if (path && window.location.pathname !== path) window.history.replaceState(null, "", path)
  }, [shownId])

  useEffect(() => {
    if (storeKey) remember(storeKey, open)
  }, [storeKey, open])

  const moveKeyboard = useEffectEvent((to: "tab" | "terminal" | undefined) => {
    if (!tab) return
    // On a phone each pane has a chip of its own.
    const chip = document.getElementById(chipId(narrow ? tab.pane : tab.key))
    // The whole tab, with its close button.
    chip?.parentElement?.scrollIntoView({ block: "nearest", inline: "nearest" })
    if (to === "tab") return chip?.focus()
    if (!to) return
    const held = document.activeElement?.matches(textarea) ? (document.activeElement as HTMLElement) : undefined
    // On a touch screen focus would bring up the keyboard; there a tap on the terminal asks for it.
    if (!held && matchMedia("(pointer: coarse)").matches) return
    const own = shown?.pane.element.querySelector<HTMLElement>(textarea)
    // A terminal still starting takes the keyboard itself; until then keys must not reach the one left behind.
    if (own) own.focus()
    else held?.blur()
  })
  // `narrow` too: the pane's element moves then, and an element that moves loses the focus.
  useEffect(() => moveKeyboard(focus?.on), [tab?.key, tab?.pane, tab?.zoomed, narrow, focus])

  const change = (next: (now: Open) => Open, keyboard: "tab" | "terminal" = "terminal") => {
    setOpen(next)
    setFocus({ on: keyboard })
  }
  const selectTab = (key: string, on: "tab" | "terminal" = "terminal") => change((now) => ({ ...now, active: key }), on)
  const select = (pane: string) => setOpen((now) => selectPane(now, pane))
  const add = (machineTarget: Target, startIn = workspace) => {
    const pane = startingPane(machineTarget, startIn)
    change((now) => addTab(now, pane))
  }
  // On the machine of the tab's pane with the keyboard, or `on` another one.
  const split = (key: string, direction: Direction, on?: Target) => {
    const from = info.get(open.tabs.find((one) => one.key === key)?.pane ?? "")
    if (!on && (!from?.machine || (key === open.active && blocked))) return
    const machineTarget = on ?? (key === open.active ? target! : from!.machine!)
    const startIn = machineTarget.id === from?.machine?.id ? (from.pane.workspace ?? workspace) : workspace
    const pane = startingPane(machineTarget, startIn)
    change((now) => splitTab(now, key, direction, pane))
  }
  const dropOnPane = (item: Dragged, at: string, side: Side) =>
    change((now) => (item.kind === "tab" ? dropTab(now, item.key, at, side) : dropPane(now, item.pane, at, side)))
  const dropOnStrip = (item: Dragged, at: number) => {
    const added = idempotencyKey()
    change((now) => (item.kind === "tab" ? moveTab(now, item.key, at) : paneToTab(now, item.pane, added, at)))
  }
  const toTab = (pane: string) => {
    const added = idempotencyKey()
    change((now) => paneToTab(now, pane, added))
  }
  const zoom = () => {
    if (tab) change((now) => updateTab(now, tab.key, { zoomed: !tab.zoomed }))
  }
  const nextPane = (key: string) => {
    const at = open.tabs.find((one) => one.key === key)
    if (!at) return
    const panes = paneIds(at.tree)
    change((now) => selectPane(now, panes[(panes.indexOf(at.pane) + 1) % panes.length]))
  }
  const showPane = (pane: string, on: "tab" | "terminal" = "terminal") => change((now) => selectPane(now, pane), on)
  const close = (pane: string, keyboard: "tab" | "terminal" = "terminal") => {
    abandon(pane)
    change((now) => closePane(now, pane), keyboard)
  }
  const closeOthers = (pane: string) => {
    const others = open.panes.map((one) => one.key).filter((key) => key !== pane)
    others.forEach(abandon)
    change((now) => selectPane(others.reduce(closePane, now), pane))
  }
  const closeWhere = (keys: string[], keyboard: "tab" | "terminal" = "terminal") => {
    if (keys.length >= open.tabs.length) return
    for (const one of open.tabs) if (keys.includes(one.key)) paneIds(one.tree).forEach(abandon)
    change((now) => closeTabs(now, keys), keyboard)
  }
  const resize = (key: string, path: number[], sizes: number[]) =>
    setOpen((now) => {
      const at = now.tabs.find((one) => one.key === key)
      return at ? updateTab(now, key, { tree: withSizes(at.tree, path, sizes) }) : now
    })

  useShortcuts((found, repeat) => {
    if (!tab || narrow) return false
    if ("split" in found) {
      // A held key splits once.
      if (!repeat) split(tab.key, found.split)
      return true
    }
    // With one pane there is nothing to move to or enlarge: those keys stay the shell's.
    if (paneIds(tab.tree).length < 2) return false
    if ("zoom" in found) zoom()
    else {
      const to = neighbour(tab.tree, tab.pane, found.move)
      if (to) change((now) => selectPane(now, to))
    }
    return true
  })

  return {
    open,
    tab,
    info,
    here,
    blocked,
    target,
    shown,
    narrow,
    add,
    split,
    dropOnPane,
    dropOnStrip,
    toTab,
    /** Shows a tab under a drag; the keyboard stays where it is. */
    showTab: (key: string) => setOpen((now) => ({ ...now, active: key })),
    zoom,
    nextPane,
    select,
    selectTab,
    showPane,
    close,
    closeOthers,
    closeWhere,
    resize,
    retry,
    keyboardHere: () => setFocus({ on: "terminal" }),
  }
}

type Session = { data?: Parameters<typeof terminalCanAttach>[0]; error: unknown }

/** A pane brought back from the last visit whose terminal has ended since leaves quietly; the last pane stays. */
function dropEnded(open: Open, sessions: Session[]): Open {
  return open.panes.reduce((now, pane, index) => {
    const { data, error } = sessions[index] ?? {}
    if (!pane.restored || (!data && !error)) return now
    const gone = data ? !terminalCanAttach(data) : error instanceof ApiError && [403, 404].includes(error.status)
    if (gone && now.panes.length > 1) return closePane(now, pane.key)
    return data || gone ? updatePane(now, pane.key, { restored: false }) : now
  }, open)
}

/** Starts the shell of every pane waiting for one. */
function useShellStarts(panes: Pane[], setOpen: (change: (now: Open) => Open) => void) {
  const queryClient = useQueryClient()
  const launched = useRef(new Set<string>())
  // Panes closed here: a shell that arrives for one has been seen by nobody.
  const closed = useRef(new Set<string>())
  useEffect(() => {
    for (const { key, id, machine, request, error, workspace } of panes) {
      if (id || error || !machine || !request || launched.current.has(request)) continue
      launched.current.add(request)
      startShell(machine.id, workspace ?? "personal", request).then(
        (shell) => {
          void queryClient.invalidateQueries({ queryKey: terminalKeys.list })
          if (closed.current.has(key)) void closeTerminal(machine.id, shell.id).catch(() => undefined)
          else setOpen((now) => updatePane(now, key, { id: shell.id, shell }))
        },
        (reason: unknown) => setOpen((now) => updatePane(now, key, { error: reason })),
      )
    }
  }, [panes, queryClient, setOpen])
  const retry = (key: string) => setOpen((now) => updatePane(now, key, { request: idempotencyKey(), error: undefined }))
  return { abandon: (key: string) => void closed.current.add(key), retry }
}

/** Before the terminal can send them to the shell, and never inside a dialog. */
function useShortcuts(act: (found: PaneShortcut, repeat: boolean) => boolean) {
  const onKey = useEffectEvent((event: KeyboardEvent) => {
    const found = paneShortcut(event, /^Mac/i.test(navigator.platform))
    if (!found || (event.target as Element).closest?.('[role="dialog"], [role="alertdialog"]')) return
    if (!act(found, event.repeat)) return
    event.preventDefault()
    event.stopPropagation()
  })
  useEffect(() => {
    const listener = (event: KeyboardEvent) => onKey(event)
    window.addEventListener("keydown", listener, true)
    return () => window.removeEventListener("keydown", listener, true)
  }, [])
}
