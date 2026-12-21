"use client"

import { CaretUpDownIcon, UsersThreeIcon } from "@phosphor-icons/react"
import { useRouter } from "next/navigation"
import { useState } from "react"
import { useApiQuery, workspacesQuery } from "@/lib/api"
import { setWorkspace } from "@/lib/workspace"
import { cn } from "@/lib/utils"
import { pickerOption } from "@/components/crumb-picker"
import { Button } from "@/components/ui/button"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/ui/command"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"

const reasons = {
  member: "Add people with a team",
  machine: "Share machines with a team",
} as const

/**
 * Free and Pro are for one person; working with other people is Teams (pricing decisions
 * 2026-10-22). "Add member" and "Share machine" in Personal open this instead of failing: one line on
 * what a team is, a searchable pick of the teams you are already in, and Create team.
 */
export function TeamsUpgradeDialog({
  reason,
  open,
  onOpenChange,
}: {
  reason: keyof typeof reasons
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const router = useRouter()
  const workspaces = useApiQuery(workspacesQuery).data
  const teams = workspaces?.filter((workspace) => workspace.kind === "team") ?? []
  const [team, setTeam] = useState("")
  const [picking, setPicking] = useState(false)
  const chosen = teams.find((entry) => entry.id === team)

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <UsersThreeIcon className="size-7 text-primary" />
          <DialogTitle>{reasons[reason]}</DialogTitle>
          <DialogDescription>A team shares machines with its members. Billed per seat.</DialogDescription>
        </DialogHeader>
        {teams.length > 0 && (
          <div className="flex gap-2">
            <Popover open={picking} onOpenChange={setPicking}>
              <PopoverTrigger
                render={
                  <Button type="button" variant="outline" className="min-w-0 flex-1 justify-between font-normal" />
                }
              >
                <span className="truncate">{chosen?.name ?? "Use a team you’re in"}</span>
                <CaretUpDownIcon className="text-muted-foreground" />
              </PopoverTrigger>
              <PopoverContent align="start" className="w-(--anchor-width) min-w-56 gap-0 p-0">
                <Command>
                  <CommandInput placeholder="Search teams" />
                  <CommandList>
                    <CommandEmpty>No teams</CommandEmpty>
                    <CommandGroup>
                      {teams.map((team) => (
                        <CommandItem
                          key={team.id}
                          value={team.name}
                          className={cn(pickerOption, team.id === chosen?.id && "font-medium")}
                          onSelect={() => {
                            setTeam(team.id)
                            setPicking(false)
                          }}
                        >
                          <span className="truncate-x trim-cap">{team.name}</span>
                        </CommandItem>
                      ))}
                    </CommandGroup>
                  </CommandList>
                </Command>
              </PopoverContent>
            </Popover>
            <Button
              disabled={!chosen}
              onClick={() => {
                if (!chosen) return
                setWorkspace(chosen.id)
                onOpenChange(false)
                router.push("/team")
              }}
            >
              Open team
            </Button>
          </div>
        )}
        <DialogFooter>
          <Button variant="ghost" size="lg" onClick={() => onOpenChange(false)}>
            Not now
          </Button>
          <Button
            size="lg"
            onClick={() => {
              onOpenChange(false)
              router.push("/team?create=1")
            }}
          >
            Create team
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
