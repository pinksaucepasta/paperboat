"use client"

import { usePathname, useSearchParams } from "next/navigation"
import { TerminalTabs } from "@/components/terminal/terminal-tabs"

/**
 * `/terminals/new?machine=…&workspace=…`: where "New terminal" opens its tab. The terminal shows at once and its
 * address becomes `/terminals/{id}` when the shell has started. Coming back to that address in this page's history
 * opens that terminal, not another new one.
 */
export function NewTerminalPage() {
  const path = usePathname()
  const params = useSearchParams()
  const machine = params.get("machine")
  if (path !== "/terminals/new") return <TerminalTabs id={/^\/terminals\/([^/]+)$/.exec(path)?.[1]} />
  return <TerminalTabs start={machine ? { machine, workspace: params.get("workspace") ?? "personal" } : undefined} />
}
