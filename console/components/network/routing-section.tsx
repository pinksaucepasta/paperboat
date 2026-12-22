"use client"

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
import { cn } from "@/lib/utils"
import { InfoTip } from "@/components/info-tip"
import { StatusDot } from "@/components/machine-status"
import { Section, SettingRow } from "@/components/section"
import { StopAndSwitch, SwitchedEdges } from "@/components/network/switch-edges"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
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
  // Without a region of yours there is no relay of yours to ask about.
  const hasRegions = Boolean(regions.data?.length)
  const pool = useApiQuery({ ...poolQuery("relay", scope), enabled: hasRegions })
  const ownRelays = useInfiniteQuery({ ...poolServersQuery("relay", scope, ""), enabled: hasRegions })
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
  const relaysLoading = regions.isPending || (hasRegions && (pool.isPending || ownRelays.isPending))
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

/**
 * The two regions that serve, picked from yours. Both serve at once and every machine stays connected to both, so there
 * is no first and second: with two picked the others wait until one is unticked.
 */
function RegionPair({ options, value, onChange }: { options: Region[]; value: string[]; onChange: (ids: string[]) => void }) {
  return (
    <ul className="flex max-h-72 flex-col divide-y divide-divider overflow-y-auto border-y border-divider">
      {options.map((region) => {
        const checked = value.includes(region.id)
        const full = value.length >= 2 && !checked
        return (
          <li key={region.id} data-serving-region={region.id}>
            <label className={cn("flex min-h-11 items-center gap-3 px-1 py-2 text-sm", full && "opacity-50")}>
              <Checkbox
                checked={checked}
                disabled={full}
                onCheckedChange={(on) => onChange(on ? [...value, region.id] : value.filter((id) => id !== region.id))}
              />
              <span className="min-w-0 flex-1 truncate">
                {region.name}
                {region.name !== region.id && (
                  <span className="font-mono text-xs text-muted-foreground"> {region.id}</span>
                )}
              </span>
              <span className="shrink-0 text-muted-foreground">
                {region.machines === 1 ? "1 machine" : `${region.machines} machines`}
              </span>
              <StatusDot online={region.ready > 0} />
            </label>
          </li>
        )
      })}
    </ul>
  )
}

/**
 * Where tunnels and previews are served: Paperboat's edges, or two of your own regions, both serving.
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
  const serving = [ownPair?.primary.id, ownPair?.fallback?.id].filter((id) => id !== undefined)
  const [regions, setRegions] = useShellState("network/routing-section.tsx:regions", serving)
  const listed = managed.data ?? []
  const [first, second] = (
    listed.filter((region) => region.status === "ready").length >= 2
      ? listed.filter((region) => region.status === "ready")
      : listed
  ).map((region) => region.id)
  const choice = () =>
    from === "paperboat"
      ? { kind: "managed" as const, primaryRegion: first, fallbackRegion: second }
      : { kind: "self_hosted" as const, primaryRegion: regions[0], fallbackRegion: regions[1] }
  const unchanged =
    from === "paperboat"
      ? current?.kind === "managed"
      : serving.length === regions.length && regions.every((id) => serving.includes(id))
  const ready = !unchanged && (from === "paperboat" ? Boolean(first && second) : regions.length === 2)
  const [switched, setSwitched] = useState<LiveItem[]>()
  // Changing who serves strands domains and what runs, so it ends on the cutover view; other regions of the same kind just close it.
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
        {from === "mine" && mine.data && options.length < 2 && (
          <p className="text-sm text-muted-foreground">
            You need two regions with an edge in each. {options.length === 1 ? "One is set up." : "None is set up yet."}
          </p>
        )}
        {from === "mine" && options.length >= 2 && (
          <Field className="gap-1.5">
            <FieldLabel className="flex items-center gap-1.5">
              Choose two regions
              <InfoTip label="About serving regions">
                Every machine stays connected to both, and both serve your tunnels and previews.
              </InfoTip>
            </FieldLabel>
            <RegionPair
              options={options}
              value={regions}
              onChange={(ids) => {
                reset()
                setRegions(ids)
              }}
            />
          </Field>
        )}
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
