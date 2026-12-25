"use client"

import type { WTerm } from "@wterm/dom"
import type { GhosttyCore } from "@wterm/ghostty"
import { useState } from "react"
import type { BrowserTerminalAPI } from "@/lib/terminal/browser-terminal-wasm"
import { loadHistory, type HistoryLoad, type HistoryOutput } from "@/lib/terminal/history"
import { terminalThemeColors, type TerminalTheme } from "@/lib/terminal/themes"

type Refs = {
  hostRef: React.RefObject<HTMLDivElement | null>
  terminalRef: React.RefObject<WTerm | null>
  coreRef: React.RefObject<GhosttyCore | null>
  newCoreRef: React.RefObject<(() => GhosttyCore) | null>
  apiRef: React.RefObject<BrowserTerminalAPI | null>
  connectionIDRef: React.RefObject<string>
  themeRef: React.RefObject<TerminalTheme>
}

/** Scrolled to the end, nothing selected, nothing half typed: only then may the screen under the person be replaced. */
function undisturbed(terminal: WTerm, composing: boolean) {
  const { element } = terminal
  const selection = window.getSelection()
  return (
    !composing &&
    element.scrollHeight - element.scrollTop - element.clientHeight < 5 &&
    !(selection && !selection.isCollapsed && element.contains(selection.anchorNode)) &&
    terminal.getSelectionText() === null
  )
}

function historyControl({ hostRef, terminalRef, coreRef, newCoreRef, apiRef, connectionIDRef, themeRef }: Refs) {
  let load: HistoryLoad | null = null
  let complete = false
  let composing = false
  let watched: HTMLElement | null = null
  const onComposition = (event: Event) => (composing = event.type === "compositionstart")
  const watch = (host: HTMLElement | null) => {
    for (const type of ["compositionstart", "compositionend"]) {
      watched?.removeEventListener(type, onComposition)
      host?.addEventListener(type, onComposition)
    }
    watched = host
  }
  const mark = (state: string) => hostRef.current?.setAttribute("data-terminal-history", state)
  const stop = () => {
    load?.cancel()
    load = null
    complete = false
    composing = false
    watch(null)
  }
  const swap = (core: GhosttyCore) => {
    const terminal = terminalRef.current
    const old = coreRef.current
    if (!terminal || !old || !undisturbed(terminal, composing)) return false
    const { cols, rows } = terminal
    core.resize(cols, rows)
    terminal.bridge = core
    old.dispose()
    coreRef.current = core
    terminal.setThemeColors(terminalThemeColors(themeRef.current))
    terminal.resize(cols, rows) // draws every row anew from the core that now has them
    complete = true
    load = null
    mark("complete")
    return true
  }
  return {
    /** After every attach. `repainted`: the screen was painted anew, so what was loaded before is gone. */
    attached(repainted: boolean) {
      if (!repainted && (complete || load)) return
      stop()
      const make = newCoreRef.current
      if (!make) return
      watch(hostRef.current)
      mark("loading")
      load = loadHistory({
        // One request at a time, on whatever connection is current: a reconnect in between fails this load.
        fetch: async (before) => (await apiRef.current?.history(connectionIDRef.current, before))?.result ?? null,
        core: make,
        swap,
        failed: () => {
          load = null
          mark("unavailable")
        },
      })
    },
    output: (output: HistoryOutput) => load?.output(output),
    stop,
  }
}

/** Loads the history behind the screen for a terminal's owner; see history.ts. */
export function useTerminalHistory(refs: Refs) {
  return useState(() => historyControl(refs))[0]
}
