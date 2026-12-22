import type { Metadata } from "next"
import { Suspense } from "react"
import { TerminalTabs } from "@/components/terminal/terminal-tabs"

export const metadata: Metadata = { title: "Terminal" }

/** Terminals get the whole tab: no console sidebar, the shown terminal's bar, a strip of tabs, then the terminal and People (see TerminalTabs). */
export default function Page({ params }: PageProps<"/terminals/[id]">) {
  return (
    // The id streams in after the static shell.
    <Suspense fallback={<div className="h-svh bg-background" />}>
      <Terminal params={params} />
    </Suspense>
  )
}

async function Terminal({ params }: Pick<PageProps<"/terminals/[id]">, "params">) {
  const { id } = await params
  return <TerminalTabs id={id} />
}
