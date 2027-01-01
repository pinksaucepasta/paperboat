"use client"

import { CheckIcon, XIcon } from "@phosphor-icons/react"
import { useId } from "react"
import { meQuery, useApiQuery, useMachines, useWorkspace } from "@/lib/api"
import { memberEmails, memberNames, teamInvitationsQuery, teamQuery } from "@/lib/teams"
import { machineOptions, targetName } from "@/lib/token-scope"
import { cn } from "@/lib/utils"
import { StatusDot, WithDot } from "@/components/status-dot"
import { Badge } from "@/components/ui/badge"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/command"
import { fieldBox, FieldValue } from "@/components/crumb-picker"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { TextButton } from "@/components/text-button"
import { useShellState } from "@/lib/use-shell-state"

const visibleChips = 3

/**
 * The machines a token reaches: a searchable multi-select, tags first, then machines with their status;
 * the picks show as removable chips (a few, then "+N more"). Targets are `tag:x` and `machine:alias`.
 */
export function TokenMachines({
  labelledBy,
  tags,
  names,
  value,
  onChange,
}: {
  /** The id of the "Machines" label; with the trigger's own text it names the control. */
  labelledBy: string
  tags: string[]
  /** The policy's canonical machine names (`names.machines`). */
  names: string[]
  value: string[]
  onChange: (targets: string[]) => void
}) {
  const machines = useMachines()
  const workspace = useWorkspace()
  // Owners' emails tell apart machines that share an alias; only a team has other owners.
  const team = workspace?.kind === "team" ? workspace.id : ""
  const members = useApiQuery({ ...teamQuery(team), enabled: Boolean(team) })
  const invitations = useApiQuery({ ...teamInvitationsQuery(team), enabled: Boolean(team) })
  const me = useApiQuery(meQuery).data
  const emails = members.data ? memberEmails(members.data, invitations.data) : new Map<string, string>()
  const people = members.data && memberNames(members.data, me?.id)
  // The policy names a machine by its owner's email; people read the owner's name.
  const ownerName = (email: string) =>
    people?.get([...emails].find(([, other]) => other.toLowerCase() === email.toLowerCase())?.[0] ?? "") ?? email
  const options = machineOptions(names, machines.data ?? [], emails)
  const triggerId = useId()
  const [open, setOpen] = useShellState("access/token-machines.tsx:open", false)
  const [all, setAll] = useShellState("access/token-machines.tsx:all", false)
  const toggle = (target: string) =>
    onChange(value.includes(target) ? value.filter((v) => v !== target) : [...value, target])
  const shown = all ? value : value.slice(0, visibleChips)
  return (
    <div className="flex flex-col gap-2">
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger render={fieldBox} id={triggerId} aria-labelledby={`${labelledBy} ${triggerId}`}>
          <FieldValue>
            <span className="truncate text-muted-foreground">
              {value.length === 0 ? "All machines" : `${value.length} selected`}
            </span>
          </FieldValue>
        </PopoverTrigger>
        <PopoverContent align="start" className="w-(--anchor-width) min-w-64 gap-0 p-0">
          <Command>
            <CommandInput placeholder="Search tags and machines" />
            <CommandList>
              <CommandEmpty>{machines.isPending ? "Loading…" : "Nothing found"}</CommandEmpty>
              {tags.length > 0 && (
                <CommandGroup heading="Tags">
                  {tags.map((tag) => (
                    <Option key={tag} target={tag} picked={value.includes(tag)} onToggle={toggle}>
                      <span className="truncate">{targetName(tag)}</span>
                    </Option>
                  ))}
                </CommandGroup>
              )}
              {options.length > 0 && (
                <CommandGroup heading="Machines">
                  {options.map((option) => (
                    <Option
                      key={option.target}
                      target={option.target}
                      picked={value.includes(option.target)}
                      onToggle={toggle}
                    >
                      <span className="flex min-w-0 items-center gap-2">
                        <WithDot dot={option.online !== undefined && <StatusDot online={option.online} />}>
                          <span className="truncate">{option.alias}</span>
                        </WithDot>
                        {option.owner && (
                          <span className="truncate text-xs text-muted-foreground">{ownerName(option.owner)}</span>
                        )}
                      </span>
                    </Option>
                  ))}
                </CommandGroup>
              )}
            </CommandList>
          </Command>
        </PopoverContent>
      </Popover>
      {value.length > 0 && (
        <div className="flex flex-wrap items-center gap-1.5">
          {shown.map((target) => (
            <Badge key={target} variant="outline" className="h-6 gap-1 pr-1 font-normal">
              <span className="max-w-40 truncate">{targetName(target)}</span>
              <TextButton
                aria-label={`Remove ${targetName(target)}`}
                className="rounded-sm text-muted-foreground hover:text-foreground"
                onClick={() => toggle(target)}
              >
                <XIcon className="size-3" />
              </TextButton>
            </Badge>
          ))}
          {value.length > visibleChips && (
            <TextButton
              className="text-xs text-muted-foreground underline-offset-4 hover:text-foreground hover:underline"
              onClick={() => setAll(!all)}
            >
              {all ? "Show fewer" : `+${value.length - visibleChips} more`}
            </TextButton>
          )}
        </div>
      )}
    </div>
  )
}

/** One row of the list: the target's name on the left, a check when picked. The popover stays open. */
function Option({
  target,
  picked,
  onToggle,
  children,
}: {
  target: string
  picked: boolean
  onToggle: (target: string) => void
  children: React.ReactNode
}) {
  return (
    <CommandItem value={target} className="[&>svg:last-child]:hidden" onSelect={() => onToggle(target)}>
      <span className="flex min-w-0 flex-1 items-center">{children}</span>
      <CheckIcon weight="bold" className={cn("size-3.5 text-primary", !picked && "invisible")} />
    </CommandItem>
  )
}
