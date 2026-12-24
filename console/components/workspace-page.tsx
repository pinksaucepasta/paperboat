"use client"

import { useRouter } from "next/navigation"
import { Fragment, useEffect, useState } from "react"
import { afterSwitch, useWorkspaceSwitch } from "@/lib/workspace"
import { openedUrl } from "@/components/list-toolbar"

/**
 * One rule for every page: selecting another workspace starts the page again, as if it was opened there. Its search,
 * page number, picked machine, open dialogs and drafts belong to the old workspace, and one thing's page closes.
 */
export function WorkspacePage({ children }: { children: React.ReactNode }) {
  const router = useRouter()
  const [switches, setSwitches] = useState(0)
  useWorkspaceSwitch((selected) => {
    const url = new URL(window.location.href)
    const to = afterSwitch(url, selected)
    // The address changes before the page starts again, which reads it.
    if (new URL(to, url).pathname === url.pathname) window.history.replaceState(null, "", to)
    else router.replace(to)
    setSwitches((count) => count + 1)
  })
  // Next passes the new address on a moment later than the page starts: filters kept in it are told here.
  useEffect(() => {
    if (switches) openedUrl(window.location.href)
  }, [switches])
  return <Fragment key={switches}>{children}</Fragment>
}
