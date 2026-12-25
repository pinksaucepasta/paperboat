"use client"

import { idempotencyKey } from "@/lib/api"
import {
  paneIds,
  parseLayout,
  removePane,
  splitPane,
  storedLayout,
  type Direction,
  type StoredLayout,
  type Tree,
} from "@/lib/terminal/panes"
import type { StartedShell } from "@/lib/terminal/queries"

/** What the terminal page has open: tabs, each a tree of panes, and the panes themselves in one flat list. */

export type Target = { id: string; name: string }

export type Pane = {
  key: string
  /** The terminal's id; "" while its shell is being started. */
  id: string
  /** Where the pane's terminal is drawn. It moves between places on the page, so the terminal never mounts again. */
  element: HTMLDivElement
  /** Brought back from the last visit and not yet seen alive: it goes quietly if its terminal has ended. */
  restored?: boolean
  /** What a pane opened here was started with; a pane opened by its address has none of these. */
  machine?: Target
  workspace?: string
  /** Idempotency key of the start: a repeated request is the same shell. */
  request?: string
  shell?: StartedShell
  error?: unknown
}

export type Tab = {
  key: string
  tree: Tree
  /** The pane with the keyboard. */
  pane: string
  /** That pane is shown alone for now. */
  zoomed?: boolean
}

export type Open = { tabs: Tab[]; panes: Pane[]; active: string }

function paneElement(): HTMLDivElement {
  const element = document.createElement("div")
  element.className = "absolute inset-0"
  return element
}

const openedPane = (id: string, restored?: boolean): Pane => ({ key: id, id, element: paneElement(), restored })

export function startingPane(machine: Target, workspace: string): Pane {
  const request = idempotencyKey()
  return { key: request, id: "", element: paneElement(), machine, workspace, request }
}

const tabOf = (pane: Pane): Tab => ({ key: idempotencyKey(), tree: { pane: pane.key }, pane: pane.key })

export function addTab(open: Open, pane: Pane): Open {
  const tab = tabOf(pane)
  return { tabs: [...open.tabs, tab], panes: [...open.panes, pane], active: tab.key }
}

export const tabWith = (open: Open, pane: string) => open.tabs.find((tab) => paneIds(tab.tree).includes(pane))

const changeTab = (open: Open, key: string, change: (tab: Tab) => Tab): Open => ({
  ...open,
  tabs: open.tabs.map((tab) => (tab.key === key ? change(tab) : tab)),
})

export const updateTab = (open: Open, key: string, change: Partial<Tab>) =>
  changeTab(open, key, (tab) => ({ ...tab, ...change }))

export const updatePane = (open: Open, key: string, change: Partial<Pane>): Open => ({
  ...open,
  panes: open.panes.map((pane) => (pane.key === key ? { ...pane, ...change } : pane)),
})

/** Shows `pane` with the keyboard. Moving to another pane ends "one pane big". */
export function selectPane(open: Open, pane: string): Open {
  const tab = tabWith(open, pane)
  if (!tab) return open
  return updateTab({ ...open, active: tab.key }, tab.key, { pane, zoomed: tab.pane === pane && tab.zoomed })
}

export function splitTab(open: Open, key: string, direction: Direction, added: Pane): Open {
  const next = changeTab(open, key, (tab) => ({
    ...tab,
    tree: splitPane(tab.tree, tab.pane, direction, added.key),
    pane: added.key,
    zoomed: false,
  }))
  return { ...next, panes: [...next.panes, added], active: key }
}

/** Without that pane: its neighbour takes the room and the keyboard, and a tab's last pane takes the tab with it. */
export function closePane(open: Open, pane: string): Open {
  const tab = tabWith(open, pane)
  if (!tab) return open
  const panes = open.panes.filter((one) => one.key !== pane)
  const tree = removePane(tab.tree, pane)
  if (!tree) return { ...closeTabs(open, [tab.key]), panes }
  const before = paneIds(tab.tree)
  const next = paneIds(tree)[Math.max(0, before.indexOf(pane) - 1)]
  return { ...updateTab(open, tab.key, { tree, pane: tab.pane === pane ? next : tab.pane, zoomed: false }), panes }
}

export function closeTabs(open: Open, keys: string[]): Open {
  const gone = new Set(open.tabs.filter((tab) => keys.includes(tab.key)).flatMap((tab) => paneIds(tab.tree)))
  const at = open.tabs.findIndex((tab) => tab.key === open.active)
  const tabs = open.tabs.filter((tab) => !keys.includes(tab.key))
  const active = tabs.some((tab) => tab.key === open.active)
    ? open.active
    : (tabs[Math.min(at, tabs.length - 1)]?.key ?? "")
  return { tabs, panes: open.panes.filter((pane) => !gone.has(pane.key)), active }
}

/** The terminal `id` shown: where it is already open, else in a new tab. */
export function showTerminal(open: Open, id: string): Open {
  const known = open.panes.find((pane) => pane.id === id)
  return known ? selectPane(open, known.key) : addTab(open, openedPane(id))
}

/** Per account and workspace, in this browser only: another account signing in here starts empty. */
export const layoutKey = (account: string, workspace: string) => `pb-terminal-layout:${account}:${workspace}`

function restore(stored: StoredLayout): Open {
  const panes: Pane[] = []
  const tabs = stored.tabs.map((tab) => {
    panes.push(...paneIds(tab.tree).map((id) => openedPane(id, true)))
    return { key: idempotencyKey(), tree: tab.tree, pane: tab.pane }
  })
  return { tabs, panes, active: tabs[stored.active].key }
}

/** What the page opens with: what this browser remembers, plus the address's terminal or the one asked for. */
export function initialOpen(
  key: string | undefined,
  id: string | undefined,
  start: { machine: string; workspace: string } | undefined,
): Open {
  let open: Open = { tabs: [], panes: [], active: "" }
  if (!id && !start) return open
  try {
    const stored = key ? parseLayout(localStorage.getItem(key)) : undefined
    if (stored) open = restore(stored)
  } catch {
    // Storage unavailable: the page opens with its address's terminal only.
  }
  if (id) return showTerminal(open, id)
  return addTab(open, startingPane({ id: start!.machine, name: "" }, start!.workspace))
}

export function remember(key: string, open: Open) {
  const ids = new Map(open.panes.map((pane) => [pane.key, pane.id]))
  const layout = storedLayout(
    open.tabs,
    open.tabs.findIndex((tab) => tab.key === open.active),
    (pane) => ids.get(pane) ?? "",
  )
  try {
    if (layout) localStorage.setItem(key, JSON.stringify(layout))
  } catch {
    // Storage unavailable: a reload opens the address's terminal only.
  }
}
