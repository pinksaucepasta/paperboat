"use client"

import { useInfiniteQuery, useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { toast } from "sonner"
import { managesWorkspace, edgesQuery, useApiQuery, type Workspace } from "@/lib/api"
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
  type PairRegion,
  type Region,
} from "@/lib/network"
import { useFeature } from "@/lib/features"
import { useShellState } from "@/lib/use-shell-state"
import { Choice } from "@/components/choice"
import { Section, SettingRow } from "@/components/section"
import { StopAndSwitch, SwitchedEdges } from "@/components/network/switch-edges"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { ToggleGroup, ToggleGroupItem } from "@/components/toggle-group"
import { ErrorMessage, errorToast } from "@/components/error-reference"

/**
 * How your traffic uses your own regions: where tunnels are served (Paperboat's regions, or one or two of yours) and whether relayed traffic stays on your relays. Shown once you have a region;
 * Paperboat's regions are never listed. Owners and admins change the pair.
 */
export function RoutingSection({ workspace }: { workspace: Workspace | undefined }) {
  const queryClient = useQueryClient()
  const scope = scopeOf(workspace)
  const id = workspace?.id ?? ""
  // Until the workspace is known the button is there (disabled), so it does not appear after the rows.
  const manage = managesWorkspace(workspace)
  const [changing, setChanging] = useShellState("network/routing-section.tsx:changing", false)
  // On a server with its own accounts the nodes that are not yours are its global nodes, not Paperboat's.
  const ownServer = useFeature("own_accounts")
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
      toast.success(
        on
          ? "Relayed traffic uses only your relays"
          : ownServer
            ? "Relayed traffic can use global nodes"
            : "Relayed traffic can use Paperboat’s relays",
      )
    },
    onError: (error) => errorToast("Couldn’t change relays", error),
  })
  const own = pair.data?.kind === "self_hosted"
  const loading = regions.isPending || pair.isPending
  // While loading the rows keep their place (labels are real, values are placeholders); with no region of yours it goes.
  if (!loading && !regions.data?.length && !own) return null
  const relaysLoading = regions.isPending || (hasRegions && (pool.isPending || ownRelays.isPending))
  const named = (region: PairRegion) => regions.data?.find((item) => own && item.id === region.id)?.name ?? region.name
  const names = own ? [pair.data?.primary, pair.data?.fallback].filter((region) => region !== undefined).map(named) : []
  const down = outage(pair.data, named)

  return (
    <>
      <Section title="Routing">
        <SettingRow
          label="Tunnels"
          description={
            loading ? (
              <Skeleton className="my-0.5 h-4 w-40" />
            ) : (
              <>
                {own
                  ? `Served from ${names.join(" and ")}`
                  : ownServer
                    ? "Served from global nodes"
                    : "Served from Paperboat"}
                {down && (
                  <p role="status" className="mt-1 text-foreground" data-outage>
                    {down}
                  </p>
                )}
              </>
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
            description={
              ownServer ? "Relayed traffic never uses global nodes." : "Relayed traffic never uses Paperboat’s relays."
            }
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

const noBackup = "none"

/** One of your regions, with a dot that says whether it is ready now. */
function RegionChoice({
  name,
  label,
  options,
  value,
  onChange,
  optional,
}: {
  name: string
  label: string
  options: Region[]
  value: string | undefined
  onChange: (id: string | undefined) => void
  optional?: boolean
}) {
  return (
    <Field className="gap-1.5" data-serving={name}>
      <FieldLabel>{label}</FieldLabel>
      <Choice
        field
        min={1}
        name={`network/routing-section.tsx:${name}`}
        title={label}
        value={value ?? noBackup}
        label={value ? undefined : optional ? "No backup" : "Choose a region"}
        options={[
          ...(optional ? [{ value: noBackup, label: "No backup" }] : []),
          ...options.map((region) => ({ value: region.id, label: region.name, online: region.ready > 0 })),
        ]}
        onChange={(next) => onChange(next === noBackup ? undefined : next)}
      />
    </Field>
  )
}

/** What a region that is down means for the workspace's tunnels; nothing while everything serves. */
function outage(pair: EdgePair | null | undefined, name: (region: PairRegion) => string) {
  const regions = pair ? [pair.primary, pair.fallback].filter((region) => region !== undefined) : []
  const down = regions.filter((region) => region.status === "unavailable")
  if (!down.length) return undefined
  const up = regions.find((region) => region.status !== "unavailable")
  if (up) return `${name(down[0])} is down. ${name(up)} serves your tunnels.`
  if (down.length > 1) return `${down.map(name).join(" and ")} are down. Your tunnels are offline until one is back.`
  return `${name(down[0])} is down and there is no backup region. Your tunnels are offline until it is back.`
}

/**
 * Where tunnels are served: Paperboat's edges, or a region of your own and, if you want one, a backup; with two, both serve.
 * Paperboat's side takes the first ready regions the server lists, two when there are two; they are not named here. Switching
 * between Paperboat and your own needs running tunnels stopped first (409).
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
  const ownServer = useFeature("own_accounts")
  const [regions, setRegions] = useShellState("network/routing-section.tsx:regions", serving)
  const listed = managed.data ?? []
  const [first, second] = listed.filter((region) => region.status === "ready").map((region) => region.id)
  const choice = () =>
    from === "paperboat"
      ? { kind: "managed" as const, primaryRegion: first, fallbackRegion: second }
      : { kind: "self_hosted" as const, primaryRegion: regions[0], fallbackRegion: regions[1] }
  const unchanged =
    from === "paperboat"
      ? current?.kind === "managed"
      : serving.length === regions.length && regions.every((id) => serving.includes(id))
  const ready = !unchanged && Boolean(from === "paperboat" ? first : regions[0])
  const [switched, setSwitched] = useState<LiveItem[]>()
  // Changing who serves strands domains and what runs, so it ends on the cutover view; other regions of the same kind just close it.
  const changed = (pair: EdgePair, stopped: LiveItem[]) => {
    queryClient.setQueryData(edgePairQuery(workspace).queryKey, pair)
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
  const pick = (ids: (string | undefined)[]) => {
    reset()
    setRegions(ids.filter((id) => id !== undefined))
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
          <DialogTitle>Tunnels</DialogTitle>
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
            variant="segmented"
          >
            <ToggleGroupItem value="mine">My regions</ToggleGroupItem>
            <ToggleGroupItem value="paperboat">{ownServer ? "Global nodes" : "Paperboat"}</ToggleGroupItem>
          </ToggleGroup>
        </Field>
        {from === "mine" && mine.data && options.length === 0 && (
          <p className="text-sm text-muted-foreground">Add a node to one of your regions first.</p>
        )}
        {from === "mine" && options.length > 0 && (
          <>
            <RegionChoice
              name="region"
              label="Region"
              options={options}
              value={regions[0]}
              onChange={(id) => pick([id, regions[1] === id ? undefined : regions[1]])}
            />
            {options.length > 1 && (
              <RegionChoice
                name="backup"
                label="Backup region, optional"
                optional
                options={options.filter((region) => region.id !== regions[0])}
                value={regions[1]}
                onChange={(id) => pick([regions[0], id])}
              />
            )}
            <p className="text-xs text-muted-foreground">
              {regions[1]
                ? "Both regions serve your tunnels. If one goes down, the other keeps them online."
                : "With one region, your tunnels are offline while it is down."}
            </p>
          </>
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
          live && <p className="text-sm text-destructive">Stop running tunnels first.</p>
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
