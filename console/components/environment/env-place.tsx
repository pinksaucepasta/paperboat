"use client"

import Link from "next/link"
import { machinesQuery, meQuery, useApiQuery, useMachine, useMachines, useWorkspace, type Machine } from "@/lib/api"
import { readTeamVault } from "@/lib/envvault/manage"
import { inVault, samePlace, type Place } from "@/lib/envvault/places"
import { listNamedVaults, namedVaultsKey } from "@/lib/recipe-vaults"
import { CommandGroup, CommandItem } from "@/components/command"
import { pickerOption } from "@/components/crumb-picker"
import { MachinePicker } from "@/components/machine-picker"
import { SearchPicker } from "@/components/search-picker"
import { Field, FieldLabel } from "@/components/ui/field"
import { ToggleGroup, ToggleGroupItem } from "@/components/toggle-group"
import { useShellState } from "@/lib/use-shell-state"
import { cn } from "@/lib/utils"

const windows = (machine: Machine | undefined) => machine?.platform.toLowerCase() === "windows"

/** The active team's variables: whether they are on, and what this member may do. Undefined in a personal workspace. */
export function useTeamVariables() {
  const workspace = useWorkspace()
  const me = useApiQuery(meQuery).data
  const team = workspace?.kind === "team" ? workspace : undefined
  const query = useApiQuery({
    queryKey: ["env-team", team?.id],
    queryFn: ({ signal }) => readTeamVault(team!.id, signal),
    enabled: Boolean(team),
  })
  const own = query.data?.members.find((member) => member.account_id === me?.id && member.active)
  const on = Boolean(query.data && query.data.key_epoch > 0)
  return team && { team, query, on, canWrite: on && own?.env_permission === "write" }
}

/** Names a place the way `pb env list` does. */
export function usePlaceLabel(places: Place[]) {
  const workspace = useWorkspace()
  const machines = useMachines()
  const alias = (id: string) => machines.data?.find((machine) => machine.id === id)?.alias
  // A value can be set for a machine of the user's that is not in this workspace any more.
  const unknown =
    machines.isSuccess && places.some((place) => !inVault(place) && place.machine && !alias(place.machine))
  const own = useApiQuery({ ...machinesQuery("personal"), enabled: unknown && workspace?.id !== "personal" })
  return (place: Place) => {
    if (inVault(place)) return `Vault ${place.vault}`
    if (place.kind === "team") return `Team ${workspace?.name ?? ""}`
    if (!place.machine) return "All your machines"
    const name = alias(place.machine) ?? own.data?.items.find((machine) => machine.id === place.machine)?.alias
    return `${name ?? "A removed machine"} only`
  }
}

type Kind = "all" | "machine" | "team" | "vault"

/** Where a dialog's variable goes: the choice, the place it means (once it is complete), and why it can't be used. */
export function usePlaceChoice(initial: { kind: Kind; machine?: string | null }) {
  const workspace = useWorkspace()
  const me = useApiQuery(meQuery).data
  const team = useTeamVariables()
  const [kind, setKind] = useShellState<Kind>("environment/env-place.tsx:kind", initial.kind)
  const [machineId, setMachineId] = useShellState<string | null>(
    "environment/env-place.tsx:machine",
    initial.machine ?? null,
  )
  const [vault, setVault] = useShellState<string | null>("environment/env-place.tsx:vault", null)
  const machine = useMachine(kind === "machine" ? machineId : undefined).data
  const machines = useMachines().data
  const problem =
    kind === "machine" && machine && me && machine.owner_account !== me.id
      ? "Only the machine’s owner can set its variables."
      : undefined
  let place: Place | undefined
  if (workspace && me && !problem) {
    const scope = { kind: "personal" as const, owner: me.id, machine: "", workspace: workspace.id }
    if (kind === "all") place = scope
    if (kind === "team") place = { ...scope, kind: "team", owner: workspace.id }
    if (kind === "machine" && machineId) place = { ...scope, machine: machineId }
    if (kind === "vault" && vault) place = { vault, workspace: workspace.id }
  }
  return {
    kind,
    setKind,
    machineId,
    setMachineId,
    vault,
    setVault,
    team,
    place,
    problem,
    // Windows treats A and a as one name, so the engine refuses such a pair where a Windows machine reads it.
    windows: kind === "machine" ? windows(machine) : kind !== "vault" && Boolean(machines?.some(windows)),
  }
}

export function PlaceField({
  choice,
  label = "Set for",
  vaults: withVaults = false,
  not,
}: {
  choice: ReturnType<typeof usePlaceChoice>
  label?: string
  /** Offer the recipe vaults too. */
  vaults?: boolean
  /** The place the variable is in now. */
  not?: Place
}) {
  const workspace = useWorkspace()
  const { kind, team, vault, problem } = choice
  const vaults = useApiQuery({
    queryKey: namedVaultsKey(workspace?.id ?? ""),
    queryFn: ({ signal }) => listNamedVaults(workspace!.id, signal),
    enabled: withVaults && Boolean(workspace),
  })
  const others = (vaults.data ?? []).filter(
    (entry) => !not || !samePlace(not, { vault: entry.name, workspace: workspace?.id ?? "" }),
  )
  const isNow = (scope: "team" | "all") =>
    Boolean(not && !inVault(not) && !not.machine && (not.kind === "team") === (scope === "team"))
  return (
    <Field className="gap-1.5" data-invalid={Boolean(problem)}>
      <FieldLabel>{label}</FieldLabel>
      <ToggleGroup
        aria-label={label}
        value={[kind]}
        onValueChange={(next) => next[0] && choice.setKind(next[0] as Kind)}
        variant="segmented"
      >
        <ToggleGroupItem value="all" disabled={isNow("all")}>
          All your machines
        </ToggleGroupItem>
        <ToggleGroupItem value="machine">One machine</ToggleGroupItem>
        {team && (
          <ToggleGroupItem value="team" disabled={isNow("team") || (team.query.isSuccess && !team.canWrite)}>
            Team
          </ToggleGroupItem>
        )}
        {others.length > 0 && <ToggleGroupItem value="vault">Vault</ToggleGroupItem>}
      </ToggleGroup>
      {kind === "machine" && <MachinePicker field value={choice.machineId} onChange={choice.setMachineId} />}
      {kind === "vault" && (
        <VaultPicker names={others.map((entry) => entry.name)} value={vault} onChange={choice.setVault} />
      )}
      <PlaceHint choice={choice} />
    </Field>
  )
}

/** One vault out of however many the workspace has. */
function VaultPicker({
  names,
  value,
  onChange,
}: {
  names: string[]
  value: string | null
  onChange: (vault: string) => void
}) {
  const [open, setOpen] = useShellState("environment/env-place.tsx:vault-open", false)
  const [search, setSearch] = useShellState("environment/env-place.tsx:vault-search", "")
  return (
    <SearchPicker
      field
      open={open}
      onOpenChange={setOpen}
      search={search}
      onSearch={setSearch}
      placeholder="Search vaults"
      empty="No vaults found"
      current={value ?? undefined}
      trigger={<span className={cn("truncate", !value && "text-muted-foreground")}>{value ?? "Choose vault"}</span>}
    >
      <CommandGroup>
        {names.map((name) => (
          <CommandItem
            key={name}
            value={name}
            className={cn(pickerOption, name === value && "font-semibold")}
            onSelect={() => {
              setOpen(false)
              setSearch("")
              onChange(name)
            }}
          >
            <span className="truncate" title={name}>
              {name}
            </span>
          </CommandItem>
        ))}
      </CommandGroup>
    </SearchPicker>
  )
}

function PlaceHint({ choice: { kind, team, problem } }: { choice: ReturnType<typeof usePlaceChoice> }) {
  if (problem) return <p className="text-xs text-destructive">{problem}</p>
  if (kind === "team") return <p className="text-xs text-muted-foreground">Machines in {team?.team.name} get it.</p>
  if (!team?.query.isSuccess || team.canWrite) return null
  return (
    <p className="text-xs text-muted-foreground">
      {team.on ? (
        `You can’t change ${team.team.name}’s variables.`
      ) : (
        <>
          {team.team.name}’s variables are off.{" "}
          <Link href="/environment/settings" className="text-foreground underline underline-offset-4">
            Open settings
          </Link>
        </>
      )}
    </p>
  )
}
