"use client"

import { needsSso, type Workspace } from "@/lib/api"
import { roleLabels } from "@/lib/teams"
import { cn } from "@/lib/utils"
import { pickerOption } from "@/components/crumb-picker"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/command"
import { useShellState } from "@/lib/use-shell-state"

/** What joining a machine means for the member: a team's role, or that someone has to accept it. */
export const joinNote = (workspace: Workspace) =>
  workspace.kind !== "team"
    ? undefined
    : workspace.approve_new_machines && workspace.role !== "owner" && workspace.role !== "admin"
      ? "Needs an owner or admin to accept"
      : (roleLabels[workspace.role] ?? workspace.role)

/**
 * The workspaces, searchable and scrolling, for every place one is picked: an account can be in a hundred. Put it in a
 * popover.
 */
export function WorkspaceList({
  name,
  workspaces,
  value,
  onSelect,
  note = (workspace) => (needsSso(workspace) ? "Needs company sign-in" : roleLabels[workspace.role]),
  disabled,
}: {
  /** Names this list's search among those on a page. */
  name: string
  workspaces: Workspace[]
  value: string
  onSelect: (id: string) => void
  note?: (workspace: Workspace) => string | undefined
  disabled?: (workspace: Workspace) => boolean
}) {
  const [search, setSearch] = useShellState(`workspace-list.tsx:search:${name}`, "")
  const query = search.trim().toLowerCase()
  const shown = workspaces.filter((workspace) => workspace.name.toLowerCase().includes(query))
  return (
    <Command shouldFilter={false} defaultValue={value}>
      <CommandInput placeholder="Search workspaces" value={search} onValueChange={setSearch} />
      <CommandList>
        <CommandEmpty>No workspaces found</CommandEmpty>
        {shown.length > 0 && (
          <CommandGroup>
            {shown.map((workspace) => {
              const said = note(workspace)
              // A sentence goes under the name, so it doesn't squeeze it away; a role stays at the end.
              const long = (said?.length ?? 0) > 16
              return (
                <CommandItem
                  key={workspace.id}
                  value={workspace.id}
                  disabled={disabled?.(workspace)}
                  className={cn(pickerOption, workspace.id === value && "font-semibold")}
                  onSelect={() => {
                    setSearch("")
                    onSelect(workspace.id)
                  }}
                >
                  <WorkspaceAvatar name={workspace.name} />
                  <span className="flex min-w-0 flex-1 flex-col">
                    <span className="truncate" title={workspace.name}>
                      {workspace.name}
                    </span>
                    {long && <span className="text-xs font-normal text-muted-foreground">{said}</span>}
                  </span>
                  {!long && <span className="shrink-0 text-xs font-normal text-muted-foreground">{said}</span>}
                </CommandItem>
              )
            })}
          </CommandGroup>
        )}
      </CommandList>
    </Command>
  )
}

export function WorkspaceAvatar({ name }: { name: string }) {
  return (
    <span
      aria-hidden
      className="flex size-5 shrink-0 items-center justify-center rounded-sm bg-primary/12 text-[10px] font-semibold text-primary dark:text-foreground"
    >
      {name.slice(0, 1).toUpperCase()}
    </span>
  )
}
