"use client"

import { CaretDownIcon, CaretUpIcon, TextAaIcon, XIcon } from "@phosphor-icons/react"
import { useEffect, useRef, useState } from "react"
import { cn } from "@/lib/utils"
import type { TerminalConnection } from "@/lib/terminal/use-terminal-connection"
import { Button } from "@/components/button"
import { Input } from "@/components/input"

export const searchShortcutName = (mac: boolean) => (mac ? "Cmd+F" : "Ctrl+Shift+F")

/** Cmd+F, Ctrl+Shift+F elsewhere: before the terminal can send it to the shell, and never inside a dialog. */
export function useSearchShortcut(active: boolean, open: () => void) {
  const latest = useRef(open)
  useEffect(() => {
    latest.current = open
  })
  useEffect(() => {
    if (!active) return
    const onKey = (event: KeyboardEvent) => {
      const mac = /^Mac/i.test(navigator.platform)
      const held = mac
        ? event.metaKey && !event.ctrlKey && !event.shiftKey
        : event.ctrlKey && event.shiftKey && !event.metaKey
      if (!held || event.altKey || (event.key.toLowerCase() !== "f" && event.code !== "KeyF")) return
      if ((event.target as Element).closest?.('[role="dialog"], [role="alertdialog"]')) return
      event.preventDefault()
      event.stopPropagation()
      latest.current()
    }
    window.addEventListener("keydown", onKey, true)
    return () => window.removeEventListener("keydown", onKey, true)
  }, [active])
}

/** Counted from the newest match, where a search starts: Enter goes on to older ones, as in Ghostty and the app. */
function countLabel(state: TerminalConnection["search"]["state"], query: string) {
  if (!query || !state) return ""
  if (state.limited) return "More than 10,000"
  if (state.activeIndex < 0) return state.searching ? "" : "No matches"
  return `${state.count - state.activeIndex} of ${state.count}`
}

/** The slim field at the top right of a terminal. Keys go here while it is open. */
export function TerminalSearch({
  search,
  asked,
  onClose,
}: {
  search: TerminalConnection["search"]
  /** Counts the times search was asked for: asking again takes the keyboard back to the field. */
  asked: number
  onClose: () => void
}) {
  const [query, setQuery] = useState("")
  const [matchCase, setMatchCase] = useState(false)
  const input = useRef<HTMLInputElement>(null)
  const { find, clear } = search
  useEffect(() => {
    input.current?.select()
    input.current?.focus()
  }, [asked])
  useEffect(() => {
    find(query, matchCase)
  }, [find, query, matchCase])
  useEffect(() => clear, [clear])
  const none = !search.state?.count
  return (
    <div
      role="search"
      className="absolute top-2 right-3 z-10 flex max-w-[calc(100%-1.5rem)] items-center gap-0.5 rounded-lg border bg-popover p-1 text-popover-foreground shadow-md"
      onKeyDown={(event) => {
        if (event.key === "Escape") onClose()
        else if (event.key === "Enter" && event.target === input.current) search.step(event.shiftKey ? 1 : -1)
        else return
        event.preventDefault()
      }}
    >
      <Input
        ref={input}
        aria-label="Search terminal"
        placeholder="Search"
        value={query}
        spellCheck={false}
        autoCapitalize="none"
        onChange={(event) => setQuery(event.target.value)}
        className="w-48 min-w-0 shrink"
      />
      <span className="min-w-16 shrink-0 px-1 text-center text-xs text-muted-foreground tabular-nums" role="status">
        {countLabel(search.state, query)}
      </span>
      <Button
        size="icon-lg"
        variant="ghost"
        aria-label="Previous match"
        disabled={none}
        onClick={() => search.step(-1)}
      >
        <CaretUpIcon />
      </Button>
      <Button size="icon-lg" variant="ghost" aria-label="Next match" disabled={none} onClick={() => search.step(1)}>
        <CaretDownIcon />
      </Button>
      <Button
        size="icon-lg"
        variant="ghost"
        aria-label="Match case"
        aria-pressed={matchCase}
        className={cn(matchCase && "bg-accent")}
        onClick={() => setMatchCase(!matchCase)}
      >
        <TextAaIcon />
      </Button>
      <Button size="icon-lg" variant="ghost" aria-label="Close search" onClick={onClose}>
        <XIcon />
      </Button>
    </div>
  )
}
