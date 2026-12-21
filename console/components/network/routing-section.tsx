"use client"

import { CaretUpDownIcon } from "@phosphor-icons/react"
import { useInfiniteQuery, useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { toast } from "sonner"
import { edgesQuery, useApiQuery, type Workspace } from "@/lib/api"
import {
  edgePairQuery,
  liveOf,
  poolQuery,
  poolServersQuery,
  refreshNetwork,
  regionsQuery,
  saveEdgePair,
  savePool,
  scopeOf,
  switchEdgesStoppingLive,
  type EdgePair,
  type LiveItem,
  type Region,
} from "@/lib/network"
import { useShellState } from "@/lib/use-shell-state"
import { pickerOption } from "@/components/crumb-picker"
import { StatusDot } from "@/components/machine-status"
import { Section, SettingRow } from "@/components/section"
import { StopAndSwitch, SwitchedEdges } from "@/components/network/switch-edges"
import { Button } from "@/components/ui/button"
import { Command, CommandEmpty, CommandGroup, CommandItem, CommandList } from "@/components/ui/command"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { ErrorMessage, errorToast } from "@/components/error-reference"

/**
 * How your traffic uses your own regions: where tunnels and previews are served (the workspace's pair of regions,
 * Paperboat's or two of yours) and whether relayed traffic stays on your relays. Shown once you have a region;
 * Paperboat's regions are never listed. Owners and admins change the pair.
 */
export function RoutingSection({ workspace }: { workspace: Workspace | undefined }) {
  const queryClient = useQueryClient()
  const scope = scopeOf(workspace)
  const id = workspace?.id ?? ""
  // Until the workspace is known the button is there (disabled), so it does not appear after the rows.
  const manage =
    !workspace || workspace.kind === "personal" || workspace?.role === "owner" || workspace?.role === "admin"
  const [changing, setChanging] = useShellState("network/routing-section.tsx:changing", false)
  const regions = useApiQuery({ ...regionsQuery(scope), enabled: Boolean(workspace) })
  const pair = useApiQuery({ ...edgePairQuery(id), enabled: Boolean(workspace) })
  const pool = useApiQuery(poolQuery("relay", scope))
  const ownRelays = useInfiniteQuery(poolServersQuery("relay", scope, ""))
  const ownIds = (ownRelays.data?.pages.flatMap((page) => page.items) ?? []).map((server) => server.installation_id)
  const only = pool.data?.mode === "self-hosted-only"
  const save = useMutation({
    mutationFn: (on: boolean) =>
      savePool(
        "relay",
        scope,
        on
          ? { mode: "self-hosted-only", installation_ids: ownIds.slice(0, 32) }
          : { mode: "mixed", installation_ids: [] },
      ),
    onSuccess: async (_, on) => {
      await refreshNetwork(queryClient)
      toast.success(on ? "Relayed traffic uses only your relays" : "Relayed traffic can use Paperboat’s relays")
    },
    onError: (error) => errorToast("Couldn’t change relays", error),
  })
  const own = pair.data?.kind === "self_hosted"
  const loading = regions.isPending || pair.isPending
  // While loading the rows keep their place (labels are real, values are placeholders); with no region of yours it goes.
  if (!loading && !regions.data?.length && !own) return null
  const relaysLoading = pool.isPending || ownRelays.isPending
  const names = own
    ? [pair.data?.primary, pair.data?.fallback]
        .filter((region) => region !== undefined)
        .map((region) => regions.data?.find((item) => item.id === region.id)?.name ?? region.name)
    : []

  return (
    <>
      <Section title="Routing">
        <SettingRow
          label="Tunnels and previews"
          description={
            loading ? (
              <Skeleton className="my-0.5 h-4 w-40" />
            ) : own ? (
              `Served from ${names.join(" and ")}`
            ) : (
              "Served from Paperboat"
            )
          }
        >
          {manage && (
            <Button variant="secondary" size="lg" disabled={!pair.isSuccess} onClick={() => setChanging(true)}>
              Change
            </Button>
          )}
        </SettingRow>
        {(relaysLoading || (ownIds.length > 0 && pool.data)) && (
          <SettingRow
            label="Use only my relays"
            htmlFor="own-relays"
            description="Relayed traffic never uses Paperboat’s relays."
          >
            <Switch
              id="own-relays"
              checked={only}
              disabled={save.isPending || relaysLoading}
              onCheckedChange={(on) => save.mutate(on)}
            />
          </SettingRow>
        )}
      </Section>
      {changing && pair.data !== undefined && (
        <ChangeServingDialog workspace={id} scope={scope} current={pair.data} onClose={() => setChanging(false)} />
      )}
    </>
  )
}

/** A region of yours to choose: name, slug when it differs, machine count, readiness, and Primary or Backup when it is one now. */
function RegionLabel({ region, role }: { region: Region; role?: string }) {
  return (
    <span className="flex min-w-0 flex-1 items-center gap-3 text-left">
      <span className="min-w-0 flex-1 truncate">
        {region.name}
        {region.name !== region.id && <span className="font-mono text-xs text-muted-foreground"> {region.id}</span>}
        <span className="text-muted-foreground">
          {" · "}
          {region.machines === 1 ? "1 machine" : `${region.machines} machines`}
        </span>
      </span>
      {role && <span className="text-xs text-muted-foreground">{role}</span>}
      <StatusDot online={region.ready > 0} />
    </span>
  )
}

/** The Primary or Backup region field: the console's picker (popover + list), like choosing a machine. */
function RegionChoice({
  id,
  options,
  value,
  roleOf,
  onChange,
}: {
  id: string
  options: Region[]
  value: string
  roleOf: (region: Region) => string | undefined
  onChange: (id: string) => void
}) {
  const [open, setOpen] = useShellState("network/routing-section.tsx:open", false)
  const chosen = options.find((option) => option.id === value)
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={
          <Button
            id={id}
            type="button"
            variant="outline"
            className="h-auto min-h-12 w-full justify-between py-1.5 font-normal"
          />
        }
      >
        {chosen ? <RegionLabel region={chosen} /> : <span className="text-muted-foreground">Choose a region</span>}
        <CaretUpDownIcon className="shrink-0 text-muted-foreground" />
      </PopoverTrigger>
      <PopoverContent align="start" className="w-(--anchor-width) gap-0 p-0">
        <Command>
          <CommandList>
            <CommandEmpty>No regions</CommandEmpty>
            <CommandGroup>
              {options.map((option) => (
                <CommandItem
                  key={option.id}
                  value={option.id}
                  className={pickerOption}
                  onSelect={() => {
                    onChange(option.id)
                    setOpen(false)
                  }}
                >
                  <RegionLabel region={option} role={roleOf(option)} />
                </CommandItem>
              ))}
            </CommandGroup>
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}

/**
 * Where tunnels and previews are served: Paperboat's edges, or two of your own regions (Primary and Backup).
 * Paperboat's side takes the first two ready regions the server lists, which are not named here. Switching between
 * the two needs running previews and tunnels stopped first (409).
 */
function ChangeServingDialog({
  workspace,
  scope,
  current,
  onClose,
}: {
  workspace: string
  scope: ReturnType<typeof scopeOf>
  current: EdgePair | null
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const managed = useApiQuery(edgesQuery)
  const mine = useApiQuery(regionsQuery(scope))
  const options = (mine.data ?? []).filter((region) => region.machines > 0)
  const ownPair = current?.kind === "self_hosted" ? current : undefined
  const [from, setFrom] = useShellState<"paperboat" | "mine">("network/routing-section.tsx:from", "mine")
  const [primary, setPrimary] = useShellState("network/routing-section.tsx:primary", ownPair?.primary.id ?? "")
  const [fallback, setFallback] = useShellState("network/routing-section.tsx:fallback", ownPair?.fallback?.id ?? "")
  const roleOf = (region: Region) =>
    ownPair?.primary.id === region.id ? "Primary" : ownPair?.fallback?.id === region.id ? "Backup" : undefined
  const listed = managed.data ?? []
  const [first, second] = (
    listed.filter((region) => region.status === "ready").length >= 2
      ? listed.filter((region) => region.status === "ready")
      : listed
  ).map((region) => region.id)
  const choice = () =>
    from === "paperboat"
      ? { kind: "managed" as const, primaryRegion: first, fallbackRegion: second }
      : { kind: "self_hosted" as const, primaryRegion: primary, fallbackRegion: fallback }
  const problem = from === "mine" && primary && primary === fallback ? "Choose two different regions." : undefined
  const unchanged = from === "paperboat" && current?.kind === "managed"
  const ready =
    !problem && !unchanged && (from === "paperboat" ? Boolean(first && second) : Boolean(primary && fallback))
  const [switched, setSwitched] = useState<LiveItem[]>()
  // Changing who serves strands domains and what runs, so it ends on the cutover view; a reorder just closes.
  const changed = (pair: EdgePair, stopped: LiveItem[]) => {
    queryClient.setQueryData(edgePairQuery(workspace).queryKey, pair)
    queryClient.invalidateQueries({ queryKey: ["previews"] })
    queryClient.invalidateQueries({ queryKey: ["tunnels"] })
    if (choice().kind === current?.kind) {
      toast.success("Regions changed")
      onClose()
    } else setSwitched(stopped)
  }
  const save = useMutation({
    mutationFn: () => saveEdgePair(workspace, choice()),
    onSuccess: (pair) => changed(pair, []),
  })
  const stopAndSwitch = useMutation({
    mutationFn: () => switchEdgesStoppingLive(workspace, choice()),
    onSuccess: ({ pair, stopped }) => changed(pair, stopped),
  })
  // The latest refusal names what is still running; any other error is shown as it is.
  const live = liveOf(stopAndSwitch.error) ?? liveOf(save.error)
  const failed = stopAndSwitch.error ?? save.error
  const failure = failed && !liveOf(failed) && <ErrorMessage error={failed} />
  const busy = save.isPending || stopAndSwitch.isPending
  const reset = () => {
    save.reset()
    stopAndSwitch.reset()
  }
  const pick = (set: (id: string) => void) => (id: string) => {
    reset()
    set(id)
  }
  if (switched)
    return (
      <Dialog open onOpenChange={(open) => !open && onClose()}>
        <DialogContent className="gap-4 sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>Regions changed</DialogTitle>
          </DialogHeader>
          <SwitchedEdges
            workspace={workspace}
            stopped={switched}
            toOwnServers={choice().kind === "self_hosted"}
            onClose={onClose}
          />
        </DialogContent>
      </Dialog>
    )
  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent className="gap-4 sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Tunnels and previews</DialogTitle>
        </DialogHeader>
        <Field className="gap-1.5">
          <FieldLabel>Served from</FieldLabel>
          <ToggleGroup
            value={[from]}
            onValueChange={(next) => {
              if (!next[0]) return
              reset()
              setFrom(next[0] as "paperboat" | "mine")
            }}
            variant="outline"
            spacing={0}
          >
            <ToggleGroupItem value="mine">My regions</ToggleGroupItem>
            <ToggleGroupItem value="paperboat">Paperboat</ToggleGroupItem>
          </ToggleGroup>
        </Field>
        {from === "mine" && (
          <>
            <Field className="gap-1.5">
              <FieldLabel htmlFor="serve-primary">Primary region</FieldLabel>
              <RegionChoice
                id="serve-primary"
                options={options}
                value={primary}
                roleOf={roleOf}
                onChange={pick(setPrimary)}
              />
            </Field>
            <Field className="gap-1.5">
              <FieldLabel htmlFor="serve-backup">Backup region</FieldLabel>
              <RegionChoice
                id="serve-backup"
                options={options}
                value={fallback}
                roleOf={roleOf}
                onChange={pick(setFallback)}
              />
            </Field>
          </>
        )}
        {problem && <p className="text-sm text-destructive">{problem}</p>}
        {failure && <p className="text-sm text-destructive">{failure}</p>}
        {live && live.items.length > 0 ? (
          <StopAndSwitch
            items={live.items}
            count={live.count}
            pending={busy}
            onConfirm={() => stopAndSwitch.mutate()}
          />
        ) : (
          live && <p className="text-sm text-destructive">Stop running previews and tunnels first.</p>
        )}
        <DialogFooter>
          <Button variant="ghost" size="lg" disabled={busy} onClick={onClose}>
            Cancel
          </Button>
          <Button
            size="lg"
            disabled={!ready || busy || Boolean(live?.items.length)}
            onClick={() => {
              stopAndSwitch.reset()
              save.mutate()
            }}
          >
            {save.isPending ? "Saving…" : "Save"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
