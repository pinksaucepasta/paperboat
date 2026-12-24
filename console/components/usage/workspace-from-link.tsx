"use client"

import { useSearchParams } from "next/navigation"
import { useEffect } from "react"
import { useApiQuery, useWorkspace, workspacesQuery } from "@/lib/api"
import { setWorkspace } from "@/lib/workspace"

/** `?workspace=<id>` (the Android app's links to usage and to a machine) opens that workspace when it is one of yours. */
export function WorkspaceFromLink() {
  const workspace = useWorkspace()
  const wanted = useSearchParams().get("workspace")
  const workspaces = useApiQuery(workspacesQuery).data
  useEffect(() => {
    // Picking another workspace here takes it out of the address first: the pick wins.
    if (new URLSearchParams(window.location.search).get("workspace") !== wanted) return
    if (wanted && wanted !== workspace?.id && workspaces?.some((item) => item.id === wanted)) setWorkspace(wanted)
  }, [wanted, workspace?.id, workspaces])
  return null
}
