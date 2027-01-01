"use client"

import { CheckIcon } from "@phosphor-icons/react"
import { keepPreviousData } from "@tanstack/react-query"
import { useState } from "react"
import { useDebounced } from "@/hooks/use-debounced"
import { useApiQuery } from "@/lib/api"
import { memberSearchQuery, type TeamMember } from "@/lib/teams"
import { cn } from "@/lib/utils"
import { CommandGroup, CommandItem } from "@/components/command"
import { pickerOption } from "@/components/crumb-picker"
import { SearchPicker } from "@/components/search-picker"

/** Picks members of a team as a form's field; the server searches them, so a team can have thousands. */
export function MemberPicker({
  team,
  value,
  placeholder,
  name,
  chosen,
  onPick,
  several = false,
  everyone,
  without,
  disabled,
}: {
  team: string
  /** What the closed picker reads. */
  value?: string
  placeholder: string
  name: (member: TeamMember) => string
  chosen?: (member: TeamMember) => boolean
  onPick: (member: TeamMember) => void
  /** The list stays open: picking a member again leaves them out. */
  several?: boolean
  /** Offers "Everyone in the team". */
  everyone?: { chosen: boolean; onPick: () => void }
  /** Members not to offer. */
  without?: string[]
  /** Members shown as unavailable and not selectable. */
  disabled?: (member: TeamMember) => boolean
}) {
  const [open, setOpen] = useState(false)
  const [search, setSearch] = useState("")
  const query = useDebounced(search.trim(), 200)
  const found = useApiQuery({ ...memberSearchQuery(team, query), enabled: open, placeholderData: keepPreviousData })
  const close = () => {
    setOpen(false)
    setSearch("")
  }
  const option = (key: string, label: string, on: boolean, pick: () => void, off = false) => (
    <CommandItem key={key} value={key} aria-checked={on} disabled={off} className={pickerOption} onSelect={pick}>
      <span className="min-w-0 flex-1 truncate">{label}</span>
      <CheckIcon weight="bold" className={cn("size-3.5 text-primary", !on && "invisible")} />
    </CommandItem>
  )
  return (
    <SearchPicker
      open={open}
      onOpenChange={setOpen}
      search={search}
      onSearch={setSearch}
      field
      serverSearch
      placeholder="Search members"
      empty={found.isError ? "Couldn’t load members" : found.isFetching ? "Searching…" : "No members found"}
      trigger={<span className={cn("truncate", !value && "text-muted-foreground")}>{value || placeholder}</span>}
    >
      <CommandGroup>
        {everyone &&
          !query &&
          !found.isError &&
          option("everyone", "Everyone in the team", everyone.chosen, () => {
            everyone.onPick()
            close()
          })}
        {!found.isError &&
          found.data?.items
            .filter((member) => member.active && !without?.includes(member.account_id))
            .map((member) =>
              option(
                member.account_id,
                name(member),
                Boolean(chosen?.(member)),
                () => {
                  onPick(member)
                  if (!several) close()
                },
                Boolean(disabled?.(member)),
              ),
            )}
      </CommandGroup>
    </SearchPicker>
  )
}
