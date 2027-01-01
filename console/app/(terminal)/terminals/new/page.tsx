import type { Metadata } from "next"
import { Suspense } from "react"
import { TerminalLoading } from "@/components/terminal/terminal-tabs"
import { NewTerminalPage } from "@/components/terminal/new-terminal-page"

export const metadata: Metadata = { title: "New terminal" }

export default function Page() {
  return (
    // The machine comes from the URL, which streams in after the static shell.
    <Suspense fallback={<TerminalLoading />}>
      <NewTerminalPage />
    </Suspense>
  )
}
