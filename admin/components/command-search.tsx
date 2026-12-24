"use client"

import dynamic from "next/dynamic"
import { useState } from "react"
import { SearchButton } from "@/components/search-button"

const Box = dynamic(() => import("@/components/command-search-box").then((m) => m.CommandSearchBox))

/** Search on every page (⌘K / Ctrl+K): it takes anything someone may have in hand and opens the record. */
export function CommandSearch() {
  // Undefined until the first opening, which loads the box.
  const [open, setOpen] = useState<boolean>()
  return (
    <>
      <SearchButton onOpen={() => setOpen(true)} onShortcut={() => setOpen(!open)} />
      {open !== undefined && <Box open={open} onOpenChange={setOpen} />}
    </>
  )
}
