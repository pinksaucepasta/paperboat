"use client"

import { MagnifyingGlassIcon } from "@phosphor-icons/react"
import { useEffect, useEffectEvent, useSyncExternalStore } from "react"
import { Kbd } from "@/components/ui/kbd"

/** The shortcut as this computer's keyboard names it; the server cannot know, so ⌘K until hydrated. */
const useShortcut = () =>
  useSyncExternalStore(
    () => () => {},
    () => (/Mac|iPhone|iPad/.test(navigator.platform) ? "⌘K" : "Ctrl K"),
    () => "⌘K",
  )

/** Search in the header, on every page: a click opens it, ⌘K / Ctrl+K opens and closes it. */
export function SearchButton({ onOpen, onShortcut }: { onOpen: () => void; onShortcut: () => void }) {
  const shortcut = useShortcut()
  const pressed = useEffectEvent(onShortcut)
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key.toLowerCase() === "k" && (event.metaKey || event.ctrlKey)) {
        event.preventDefault()
        pressed()
      }
    }
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [])
  return (
    <button
      type="button"
      onClick={onOpen}
      className="flex h-8 items-center gap-2 rounded-md px-2 text-sm text-muted-foreground transition-colors outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30 lg:w-60 lg:bg-surface lg:px-2.5"
      aria-label="Search"
    >
      <MagnifyingGlassIcon className="size-4" />
      <span className="hidden flex-1 text-left lg:inline">Search</span>
      <Kbd className="hidden lg:inline-flex">{shortcut}</Kbd>
    </button>
  )
}
