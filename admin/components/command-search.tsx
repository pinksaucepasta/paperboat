"use client"

import dynamic from "next/dynamic"
import { useState } from "react"
import { SearchButton } from "@/components/search-button"
import { orReload, useLoadWhenIdle } from "@/lib/load-later"

const loadBox = () => import("@/components/command-search-box").then((m) => m.CommandSearchBox)
const Box = dynamic(orReload(loadBox))

/** Search on every page (⌘K / Ctrl+K): it takes anything someone may have in hand and opens the record. */
export function CommandSearch() {
  useLoadWhenIdle(loadBox)
  // Undefined until the first opening, which adds the box.
  const [open, setOpen] = useState<boolean>()
  return (
    <>
      <SearchButton onOpen={() => setOpen(true)} onShortcut={() => setOpen(!open)} />
      {open !== undefined && <Box open={open} onOpenChange={setOpen} />}
    </>
  )
}
