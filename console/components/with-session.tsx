import { headers } from "next/headers"
import { redirect } from "next/navigation"
import { Suspense } from "react"
import { safeReturnPath } from "@/lib/return-path"
import { prefetchSession, type PageReads } from "@/lib/server/prefetch"
import { ServerData } from "@/components/server-data"
import { ShellScope } from "@/lib/use-shell-state"

/**
 * Renders `children` with the visitor's session (user, workspaces, billing) and the page's own first
 * `reads` already in the query cache, so the HTML arrives filled in, and pages that read search
 * params render on the server instead of only after hydration. The static shell shows `children`
 * meanwhile, hidden for its first 300 ms.
 */
export function WithSession({
  reads,
  children,
}: {
  reads?: PageReads
  children: React.ReactNode
}) {
  return (
    // The shell waits a moment before showing (globals.css .shell-delay); a fast server render
    // replaces it unseen. The wrapper keeps the frame's flex column.
    <Suspense
      fallback={
        <div className="shell-delay flex min-h-0 flex-1 flex-col">
          <ShellScope>{children}</ShellScope>
        </div>
      }
    >
      <Session reads={reads}>{children}</Session>
    </Suspense>
  )
}

/** `WithSession` without its shell, for a page whose children must not run before their data (a terminal connects). */
export async function Session({ reads, children }: { reads?: PageReads; children: React.ReactNode }) {
  const { state, workspace, viewer, ended } = await prefetchSession(reads)
  // An expired cookie still passes the proxy; send it to sign-in now, not after the page loads.
  if (ended) {
    const path = safeReturnPath((await headers()).get("x-pb-path"))
    redirect(path && path !== "/" ? `/auth/sign-in?return_to=${encodeURIComponent(path)}` : "/auth/sign-in")
  }
  return (
    <ServerData state={state} workspace={workspace} viewer={viewer}>
      {children}
    </ServerData>
  )
}
