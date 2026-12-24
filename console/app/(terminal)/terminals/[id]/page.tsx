import type { Metadata } from "next"
import { Suspense } from "react"
import { ServerMaintenance, Session } from "@/components/with-session"
import { queryKeys } from "@/lib/query-keys"
import { readGeneration } from "@/lib/server/prefetch"
import { TerminalPreload } from "@/components/terminal/terminal-preload"
import { TerminalTabs } from "@/components/terminal/terminal-tabs"

export const metadata: Metadata = { title: "Terminal" }

/** Terminals get the whole tab: no console sidebar, the shown terminal's bar, a strip of tabs, then the terminal and People (see TerminalTabs). */
export default function Page({ params }: PageProps<"/terminals/[id]">) {
  return (
    <>
      <TerminalPreload />
      {/* The id streams in after the static shell. */}
      <Suspense fallback={<div className="h-svh bg-background" />}>
        <Terminal params={params} />
      </Suspense>
    </>
  )
}

async function Terminal({ params }: Pick<PageProps<"/terminals/[id]">, "params">) {
  const { id } = await params
  return (
    <Session
      reads={() => [
        { key: queryKeys.terminal(id), path: `terminal-sessions/${encodeURIComponent(id)}/sharing` },
        readGeneration,
      ]}
    >
      <ServerMaintenance />
      <TerminalTabs id={id} />
    </Session>
  )
}
