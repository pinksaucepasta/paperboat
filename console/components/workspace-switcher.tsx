"use client"

import { useApiQuery, useWorkspace, workspacesQuery } from "@/lib/api"
import { cn } from "@/lib/utils"
import { setWorkspace } from "@/lib/workspace"
import { CrumbPickerTrigger, headerPanel } from "@/components/crumb-picker"
import { WorkspaceAvatar, WorkspaceList } from "@/components/workspace-list"
import { Popover, PopoverContent } from "@/components/ui/popover"
import { Skeleton } from "@/components/ui/skeleton"
import { useShellState } from "@/lib/use-shell-state"

/**
 * First breadcrumb on every page: which workspace everything to its right belongs to. Built
 * like the machine picker (same trigger, search and rows) so the two crumbs behave alike.
 */
export function WorkspaceSwitcher() {
  const { data: workspaces } = useApiQuery(workspacesQuery)
  const current = useWorkspace()
  const [open, setOpen] = useShellState("workspace-switcher.tsx:open", false)

  if (!current) return <Skeleton className="my-1.5 h-4 w-24" />

  const choose = (id: string) => {
    setOpen(false)
    if (id !== current.id) setWorkspace(id)
  }

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <CrumbPickerTrigger>
        <WorkspaceAvatar name={current.name} />
        <span className="hidden max-w-40 truncate-x trim-cap sm:inline">{current.name}</span>
      </CrumbPickerTrigger>
      <PopoverContent align="start" className={cn("w-80 max-w-(--available-width) gap-0 p-0", headerPanel)}>
        <WorkspaceList name="switcher" workspaces={workspaces ?? []} value={current.id} onSelect={choose} />
      </PopoverContent>
    </Popover>
  )
}
