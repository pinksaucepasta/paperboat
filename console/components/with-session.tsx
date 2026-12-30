import { headers } from "next/headers"
import { redirect } from "next/navigation"
import { Suspense } from "react"
import { safeReturnPath } from "@/lib/return-path"
import { prefetchMaintenance, prefetchSession, type PageReads } from "@/lib/server/prefetch"
import { MaintenanceFound } from "@/components/maintenance"
import { ServerData } from "@/components/server-data"
import { ShellDelay } from "@/components/shell-delay"
import { ShellScope } from "@/lib/use-shell-state"

/**
 * Renders `children` with the visitor's session (user, workspaces, billing) and the page's own first
 * `reads` already in the query cache, so the HTML arrives filled in, and pages that read search
 * params render on the server instead of only after hydration. A read that takes longer than a moment follows in the
 * same response. The static shell shows `children` meanwhile (ShellDelay).
 */
export function WithSession({ reads, children }: { reads?: PageReads; children: React.ReactNode }) {
  return (
    // The shell waits a moment before showing (globals.css .shell-delay); a fast server render
    // replaces it unseen. The wrapper keeps the frame's flex column.
    <Suspense
      fallback={
        <ShellDelay>
          <ShellScope>{children}</ShellScope>
        </ShellDelay>
      }
    >
      <Session reads={reads}>{children}</Session>
    </Suspense>
  )
}

/** `WithSession` without its shell, for a page whose children must not run before their data (a terminal connects). */
export async function Session({ reads, children }: { reads?: PageReads; children: React.ReactNode }) {
  const { state, late, workspace, viewer, ended } = await prefetchSession(reads)
  // An expired cookie still passes the proxy; send it to sign-in now, not after the page loads.
  if (ended) {
    const path = safeReturnPath((await headers()).get("x-pb-path"))
    redirect(path && path !== "/" ? `/auth/sign-in?return_to=${encodeURIComponent(path)}` : "/auth/sign-in")
  }
  return (
    <ServerData state={state} late={late} workspace={workspace} viewer={viewer}>
      {children}
    </ServerData>
  )
}

/** The maintenance page in the first HTML; once per page, beside its sessions. */
export async function ServerMaintenance() {
  const maintenance = await prefetchMaintenance()
  return maintenance ? <MaintenanceFound maintenance={maintenance} /> : null
}
