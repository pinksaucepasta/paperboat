"use client"

import { useRouter } from "next/navigation"
import { needsSso, useApiQuery, useWorkspace, workspacesQuery } from "@/lib/api"
import { setWorkspace } from "@/lib/workspace"
import { cn } from "@/lib/utils"
import { CrumbPickerTrigger, pickerOption } from "@/components/crumb-picker"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/ui/command"
import { Popover, PopoverContent } from "@/components/ui/popover"
import { Skeleton } from "@/components/ui/skeleton"
import { roleLabels } from "@/lib/teams"
import { useShellState } from "@/lib/use-shell-state"

export function useSwitchWorkspace() {
  const router = useRouter()
  return (id: string) => {
    setWorkspace(id)
    // A machine page belongs to the workspace it was opened from.
    if (window.location.pathname.startsWith("/machines/")) router.push("/")
  }
}

/**
 * First breadcrumb on every page: which workspace everything to its right belongs to. Built
 * like the machine picker (same trigger, search and rows) so the two crumbs behave alike.
 */
export function WorkspaceSwitcher() {
  const { data: workspaces } = useApiQuery(workspacesQuery)
  const current = useWorkspace()
  const switchTo = useSwitchWorkspace()
  const [open, setOpen] = useShellState("workspace-switcher.tsx:open", false)
  const [search, setSearch] = useShellState("workspace-switcher.tsx:search", "")

  if (!current) return <Skeleton className="my-1.5 h-4 w-24" />

  const query = search.trim().toLowerCase()
  const shown = workspaces?.filter((workspace) => workspace.name.toLowerCase().includes(query)) ?? []

  const choose = (id: string) => {
    setOpen(false)
    setSearch("")
    if (id !== current.id) switchTo(id)
  }

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        setOpen(next)
        if (!next) setSearch("")
      }}
    >
      <CrumbPickerTrigger>
        <WorkspaceAvatar name={current.name} />
        <span className="hidden max-w-40 truncate-x trim-cap sm:inline">{current.name}</span>
      </CrumbPickerTrigger>
      <PopoverContent align="start" className="w-80 max-w-(--available-width) gap-0 p-0">
        <Command shouldFilter={false} defaultValue={current.id}>
          <CommandInput placeholder="Search workspaces" value={search} onValueChange={setSearch} />
          <CommandList>
            <CommandEmpty>No workspaces found</CommandEmpty>
            {shown.length > 0 && (
              <CommandGroup>
                {shown.map((workspace) => (
                  <CommandItem
                    key={workspace.id}
                    value={workspace.id}
                    className={cn(pickerOption, workspace.id === current.id && "font-semibold")}
                    onSelect={() => choose(workspace.id)}
                  >
                    <WorkspaceAvatar name={workspace.name} />
                    <span className="min-w-0 flex-1 truncate-x trim-cap">{workspace.name}</span>
                    <span className="shrink-0 text-xs font-normal text-muted-foreground">
                      {needsSso(workspace) ? "Needs SSO sign-in" : roleLabels[workspace.role]}
                    </span>
                  </CommandItem>
                ))}
              </CommandGroup>
            )}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}

function WorkspaceAvatar({ name }: { name: string }) {
  return (
    <span
      aria-hidden
      className="flex size-5 shrink-0 items-center justify-center rounded-sm bg-primary/12 text-[10px] font-semibold text-primary dark:text-foreground"
    >
      {name.slice(0, 1).toUpperCase()}
    </span>
  )
}
