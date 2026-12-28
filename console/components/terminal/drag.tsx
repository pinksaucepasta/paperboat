"use client"

import { useEffect, useRef, useState } from "react"
import { dropSide, paneMinSize, type Side } from "@/lib/terminal/panes"

/**
 * Dragging a tab or a pane, with the browser's own drag and drop (Escape cancels): onto a half of a pane to split it,
 * onto the strip to reorder or to give a pane its own tab, and onto another tab's chip, which opens that tab.
 */

export type Dragged = { kind: "tab"; key: string } | { kind: "pane"; pane: string }

/** How long over another tab's chip before that tab opens. */
const openAfterMs = 500

export type DragSource = Pick<React.HTMLAttributes<HTMLElement>, "draggable" | "onDragStart" | "onDragEnd">

export function useTerminalDrag(showTab: (key: string) => void, dropOnStrip: (item: Dragged, at: number) => void) {
  const [dragged, setDragged] = useState<Dragged | null>(null)
  /** Where in the strip a drop would go: before the tab at `at`, drawn `left` pixels into the strip. */
  const [insert, setInsert] = useState<{ at: number; left: number } | null>(null)
  const hover = useRef<{ key: string; timer: number } | null>(null)
  const leaveTab = () => {
    window.clearTimeout(hover.current?.timer)
    hover.current = null
  }
  const end = () => {
    leaveTab()
    setInsert(null)
    setDragged(null)
  }
  useEffect(() => () => window.clearTimeout(hover.current?.timer), [])
  // The pointer moves again only once a drag is over: should its end ever go unheard, nothing stays over the page.
  useEffect(() => {
    if (!dragged) return
    const over = () => end()
    window.addEventListener("pointermove", over, { once: true })
    return () => window.removeEventListener("pointermove", over)
  })

  const source = (item: Dragged): DragSource => ({
    draggable: true,
    onDragStart: (event) => {
      // Firefox starts no drag without data; a type of our own, so that a terminal takes it for no text.
      event.dataTransfer.setData("application/x-paperboat-terminal", item.kind === "tab" ? item.key : item.pane)
      event.dataTransfer.effectAllowed = "move"
      // Chrome ends a drag whose start changes the page: the places to drop on come a moment later.
      window.setTimeout(() => setDragged(item))
    },
    onDragEnd: end,
  })

  /** On a tab's chip: held over it, its tab opens so that the drop can go into it. */
  const chip = (key: string) => ({
    onDragOver: () => {
      // Not the dragged tab's own chip: a drag starts over it, and it takes no drop from itself.
      if (!dragged || (dragged.kind === "tab" && dragged.key === key) || hover.current?.key === key) return
      leaveTab()
      hover.current = { key, timer: window.setTimeout(() => showTab(key), openAfterMs) }
    },
    onDragLeave: (event: React.DragEvent) => {
      if (hover.current?.key === key && !event.currentTarget.contains(event.relatedTarget as Node | null)) leaveTab()
    },
  })

  const strip = {
    onDragOver: (event: React.DragEvent) => {
      if (!dragged) return
      event.preventDefault()
      event.dataTransfer.dropEffect = "move"
      const box = event.currentTarget.getBoundingClientRect()
      const chips = [...event.currentTarget.querySelectorAll('[role="tab"]')].map((tab) =>
        tab.parentElement!.getBoundingClientRect(),
      )
      const at = chips.filter((one) => one.left + one.width / 2 < event.clientX).length
      const left = (at < chips.length ? chips[at].left - 2 : (chips.at(-1)?.right ?? box.left) + 2) - box.left
      setInsert((now) => (now?.at === at && now.left === left ? now : { at, left }))
    },
    onDragLeave: (event: React.DragEvent) => {
      if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setInsert(null)
    },
    onDrop: (event: React.DragEvent) => {
      if (!dragged || !insert) return
      event.preventDefault()
      dropOnStrip(dragged, insert.at)
      end()
    },
  }

  return { dragged, insertAt: insert?.left, source, chip, strip, end }
}

/**
 * Lies over the shown tab while something is dragged: the half of the pane under the pointer where a drop would go.
 * `own` are the dragged panes, which take no drop.
 */
export function DropZones({ own, onDrop }: { own: string[]; onDrop: (target: string, side: Side) => void }) {
  const [zone, setZone] = useState<{ target: string; side: Side; box: React.CSSProperties } | null>(null)
  const find = (event: React.DragEvent<HTMLElement>) => {
    const { clientX: x, clientY: y } = event
    const panes = event.currentTarget.parentElement!.querySelectorAll<HTMLElement>(
      '[role="tabpanel"]:not([inert]) [data-pane-key]',
    )
    for (const pane of panes) {
      const box = pane.getBoundingClientRect()
      if (x < box.left || x >= box.right || y < box.top || y >= box.bottom) continue
      const target = pane.dataset.paneKey!
      // Beside one pane shown big, the others are not seen and take no drop.
      if (!pane.checkVisibility({ visibilityProperty: true })) continue
      if (own.includes(target)) return null
      const side = dropSide(x - box.left, y - box.top, box.width, box.height)
      const across = side === "left" || side === "right"
      if ((across ? box.width : box.height) / 2 < paneMinSize) return null
      const area = event.currentTarget.getBoundingClientRect()
      return {
        target,
        side,
        box: {
          left: box.left - area.left + (side === "right" ? box.width / 2 : 0),
          top: box.top - area.top + (side === "down" ? box.height / 2 : 0),
          width: across ? box.width / 2 : box.width,
          height: across ? box.height : box.height / 2,
        },
      }
    }
    return null
  }
  return (
    <div
      className="absolute inset-0 z-30"
      data-drop-zones
      onDragOver={(event) => {
        const found = find(event)
        setZone(found)
        if (!found) return
        event.preventDefault()
        event.dataTransfer.dropEffect = "move"
      }}
      onDragLeave={() => setZone(null)}
      onDrop={(event) => {
        event.preventDefault()
        const found = find(event)
        if (found) onDrop(found.target, found.side)
      }}
    >
      {zone && (
        <div
          className="pointer-events-none absolute border border-brand bg-brand/25"
          style={zone.box}
          data-drop-side={zone.side}
        />
      )}
    </div>
  )
}
