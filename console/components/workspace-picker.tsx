"use client"

import type { Workspace } from "@/lib/api"
import { cn } from "@/lib/utils"
import { fieldBox, FieldValue } from "@/components/crumb-picker"
import { joinNote, WorkspaceList } from "@/components/workspace-list"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { useShellState } from "@/lib/use-shell-state"

/**
 * Choose a workspace: one field, however many there are, over the searchable list the switcher has. Under it, what the
 * choice means (`note`: by default what joining a machine to it means). `brand` is for the blue approval screens.
 */
export function WorkspacePicker({
  id,
  label = "Workspace",
  workspaces,
  value,
  onChange,
  tone = "default",
  disabled,
  note = joinNote,
  unavailable,
  placeholder,
}: {
  id?: string
  /** What the field is called where it stands: the words of the label beside it. */
  label?: string
  workspaces: Workspace[]
  value: string
  onChange: (id: string) => void
  tone?: "brand" | "default"
  disabled?: boolean
  note?: (workspace: Workspace) => string | undefined
  /** A workspace that is listed (its note says why) but can't be picked. */
  unavailable?: (workspace: Workspace) => boolean
  placeholder?: string
}) {
  const brand = tone === "brand"
  const [open, setOpen] = useShellState(`workspace-picker.tsx:open:${id ?? "workspace"}`, false)
  const selected = workspaces.find((workspace) => workspace.id === value)
  const said = selected && note(selected)
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger
          render={fieldBox}
          id={id}
          aria-label={label}
          disabled={disabled}
          className={
            brand
              ? "h-11 border-0 bg-white/15 text-sm text-white hover:bg-white/25 hover:text-white aria-expanded:bg-white/25 aria-expanded:text-white dark:bg-white/15 dark:hover:bg-white/25 [&>svg]:text-white/75"
              : undefined
          }
        >
          <FieldValue>
            <span className={cn("truncate", !selected && "text-muted-foreground")}>
              {selected?.name ?? placeholder}
            </span>
          </FieldValue>
        </PopoverTrigger>
        <PopoverContent align="start" className="w-(--anchor-width) max-w-(--available-width) min-w-64 gap-0 p-0">
          <WorkspaceList
            name={id ?? "workspace"}
            workspaces={workspaces}
            value={value}
            note={note}
            disabled={unavailable}
            onSelect={(next) => {
              setOpen(false)
              onChange(next)
            }}
          />
        </PopoverContent>
      </Popover>
      {said && <p className={cn("text-xs", brand ? "text-white/75" : "text-muted-foreground")}>{said}</p>}
    </div>
  )
}
