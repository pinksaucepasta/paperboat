"use client"

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useState, type ReactNode } from "react"
import { toast } from "sonner"
import { managesWorkspace, useApiQuery, type Workspace } from "@/lib/api"
import {
  edgePairQuery,
  liveOf,
  poolQuery,
  previewEdgePair,
  refreshNetwork,
  regionsQuery,
  saveEdgePair,
  savePool,
  scopeOf,
  switchEdgesStoppingLive,
  type EdgePair,
  type EdgePairChange,
  type LiveItem,
  type PairRegion,
  type Pool,
  type Region,
} from "@/lib/network"
import { useFeature } from "@/lib/features"
import { useShellState } from "@/lib/use-shell-state"
import { Choice } from "@/components/choice"
import { Section, SettingRow } from "@/components/section"
import { StopAndSwitch, SwitchPreview, SwitchedEdges } from "@/components/network/switch-edges"
import { DomainsLink, needsDomain } from "@/components/domains/domains-link"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Skeleton } from "@/components/ui/skeleton"
import { ToggleGroup, ToggleGroupItem } from "@/components/toggle-group"
import { ErrorMessage, errorToast } from "@/components/error-reference"

type RelayMode = Pool["mode"]

/** Labels for relay pool modes, matching cloud vs self-hosted wording. */
function relayLabels(ownServer: boolean): Record<RelayMode, string> {
  return {
    mixed: ownServer ? "Global and mine" : "Paperboat and mine",
    "self-hosted-only": "Only mine",
    "managed-only": ownServer ? "Only global" : "Only Paperboat",
  }
}

/**
 * How traffic uses global/Paperboat and own nodes: Tunnels and Relays rows shown in every workspace.
 * Paperboat's regions are never listed. Owners and admins change a workspace's tunnels; the relay pool is account-scoped.
 */
export function RoutingSection({ workspace }: { workspace: Workspace | undefined }) {
  const scope = scopeOf(workspace)
  const id = workspace?.id ?? ""
  const manage = managesWorkspace(workspace)
  const [changing, setChanging] = useShellState<"tunnels" | "relays" | undefined>(
    "network/routing-section.tsx:changing",
    undefined,
  )
  // On a server with its own accounts the nodes that are not yours are its global nodes, not Paperboat's.
  const ownServer = useFeature("own_accounts")
  const regions = useApiQuery({ ...regionsQuery(scope), enabled: Boolean(workspace) })
  const pair = useApiQuery({ ...edgePairQuery(id), enabled: Boolean(workspace) })
  const pool = useApiQuery({ ...poolQuery("relay", scope), enabled: Boolean(workspace) })

  const own = pair.data?.kind === "self_hosted"
  const tunnelsLoading = regions.isPending || pair.isPending
  const hasOwnTunnel = own || (regions.data ?? []).some((region) => region.machines > 0)
  const named = (region: PairRegion) => regions.data?.find((item) => own && item.id === region.id)?.name ?? region.name
  const names = own ? [pair.data?.primary, pair.data?.fallback].filter((region) => region !== undefined).map(named) : []
  const down = own ? outage(pair.data, named) : undefined

  const relaysLoading = pool.isPending
  const hasOwnRelay = (pool.data?.installation_ids.length ?? 0) > 0
  const relayMode: RelayMode = pool.data?.mode ?? "mixed"
  const labels = relayLabels(ownServer)
  const canChangeRelays = !relaysLoading && pool.isSuccess && (hasOwnRelay || relayMode === "self-hosted-only")
  const relayText =
    !hasOwnRelay && relayMode !== "self-hosted-only" ? (ownServer ? "Global nodes" : "Paperboat") : labels[relayMode]

  return (
    <>
      <Section title="Routing">
        <SettingRow
          label="Tunnels"
          description={
            tunnelsLoading ? (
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
          {manage && !tunnelsLoading && pair.isSuccess && hasOwnTunnel && (
            <Button variant="outline" size="lg" onClick={() => setChanging("tunnels")}>
              Change
            </Button>
          )}
        </SettingRow>
        <SettingRow label="Relays" description={relaysLoading ? <Skeleton className="my-0.5 h-4 w-40" /> : relayText}>
          {canChangeRelays && (
            <Button variant="outline" size="lg" onClick={() => setChanging("relays")}>
              Change
            </Button>
          )}
        </SettingRow>
      </Section>
      {changing === "tunnels" && pair.data !== undefined && (
        <ChangeTunnelsDialog workspace={id} scope={scope} current={pair.data} onClose={() => setChanging(undefined)} />
      )}
      {changing === "relays" && pool.data !== undefined && (
        <ChangeRelaysDialog scope={scope} current={relayMode} onClose={() => setChanging(undefined)} />
      )}
    </>
  )
}

const automatic = "automatic"
const noBackup = "none"

/** Shared dialog shell for Tunnels and Relays routing choices. */
function RoutingDialog<T extends string>({
  title,
  choices,
  value,
  onValueChange,
  busy,
  saving,
  saveDisabled,
  error,
  extra,
  hideFooter,
  onSave,
  onClose,
  children,
}: {
  title: string
  choices: { value: T; label: string }[]
  value: T
  onValueChange: (next: T) => void
  busy: boolean
  saving: boolean
  saveDisabled: boolean
  error?: unknown
  extra?: ReactNode
  hideFooter?: boolean
  onSave: () => void
  onClose: () => void
  children?: ReactNode
}) {
  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent className="gap-4 sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
        </DialogHeader>
        <Field className="gap-1.5">
          <FieldLabel>Served from</FieldLabel>
          <ToggleGroup
            value={[value]}
            onValueChange={(next) => {
              if (next[0]) onValueChange(next[0] as T)
            }}
            variant="segmented"
            className={
              choices.length > 2
                ? "max-sm:flex max-sm:h-auto max-sm:flex-col max-sm:[&>button]:h-8 max-sm:[&>button]:px-2"
                : undefined
            }
          >
            {choices.map((choice) => (
              <ToggleGroupItem key={choice.value} value={choice.value}>
                {choice.label}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
        </Field>
        {children}
        {error ? (
          <p className="text-sm text-destructive">
            <ErrorMessage error={error} />
            <DomainsLink error={error} onClick={onClose} />
          </p>
        ) : null}
        {extra}
        {!hideFooter && (
          <DialogFooter>
            <Button variant="outline" size="lg" disabled={busy} onClick={onClose}>
              Cancel
            </Button>
            <Button size="lg" disabled={saveDisabled || busy} onClick={onSave}>
              {saving ? "Saving…" : "Save"}
            </Button>
          </DialogFooter>
        )}
      </DialogContent>
    </Dialog>
  )
}

/** One of your regions, with a dot that says whether it is ready now. */
function RegionChoice({
  name,
  label,
  options,
  value,
  onChange,
  automaticFirst,
  optional,
}: {
  name: string
  label: string
  options: Region[]
  value: string | undefined
  onChange: (id: string | undefined) => void
  automaticFirst?: boolean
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
        value={value ?? (automaticFirst ? automatic : noBackup)}
        label={value ? undefined : automaticFirst ? "Automatic (closest)" : optional ? "No backup" : undefined}
        options={[
          ...(automaticFirst ? [{ value: automatic, label: "Automatic (closest)" }] : []),
          ...(optional ? [{ value: noBackup, label: "No backup" }] : []),
          ...options.map((region) => ({ value: region.id, label: region.name, online: region.ready > 0 })),
        ]}
        onChange={(next) => onChange(next === automatic || next === noBackup ? undefined : next)}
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
 * Where tunnels are served: Paperboat/global nodes (always automatic, no region ids sent), or your own nodes
 * (automatic closest by default, or one region and an optional backup). Switching between the two needs running
 * tunnels stopped first (409).
 */
function ChangeTunnelsDialog({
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
  const mine = useApiQuery(regionsQuery(scope))
  const options = (mine.data ?? []).filter((region) => region.machines > 0)
  const ownPair = current?.kind === "self_hosted" ? current : undefined
  const serving =
    ownPair && !ownPair.automatic ? [ownPair.primary.id, ownPair.fallback?.id].filter((id) => id !== undefined) : []
  const ownServer = useFeature("own_accounts")
  const [from, setFrom] = useShellState<"paperboat" | "mine">(
    "network/routing-section.tsx:from",
    current?.kind === "self_hosted" ? "mine" : "paperboat",
  )
  const [regions, setRegions] = useShellState("network/routing-section.tsx:regions", serving)
  const choice = () =>
    from === "paperboat"
      ? { kind: "managed" as const }
      : regions.length === 0
        ? { kind: "self_hosted" as const }
        : { kind: "self_hosted" as const, primaryRegion: regions[0], fallbackRegion: regions[1] }
  const unchanged =
    from === "paperboat"
      ? current?.kind === "managed" && current.automatic
      : regions.length === 0
        ? current?.kind === "self_hosted" && current.automatic
        : current?.kind === "self_hosted" &&
          !current.automatic &&
          serving.length === regions.length &&
          regions.every((id, index) => serving[index] === id)
  const ready = !unchanged && (from === "paperboat" || options.length > 0)
  const selected = choice()
  const switchingKind = ready && selected.kind !== current?.kind
  const [switched, setSwitched] = useState<
    { stopped: LiveItem[] } & Pick<EdgePairChange, "new_addresses" | "not_served">
  >()
  const preview = useQuery({
    queryKey: ["edges", "pair", "preview", workspace, selected.kind, selected.primaryRegion, selected.fallbackRegion],
    queryFn: ({ signal }) => previewEdgePair(workspace, selected, signal),
    enabled: switchingKind && !switched,
    staleTime: 0,
    retry: false,
  })
  // Changing who serves strands domains and what runs, so it ends on the cutover view; other regions of the same kind just close it.
  const changed = (result: EdgePairChange, stopped: LiveItem[]) => {
    const pair: EdgePair = {
      kind: result.kind,
      automatic: result.automatic,
      primary: result.primary,
      ...(result.fallback && { fallback: result.fallback }),
    }
    queryClient.setQueryData(edgePairQuery(workspace).queryKey, pair)
    queryClient.invalidateQueries({ queryKey: ["tunnels"] })
    if (selected.kind === current?.kind) {
      toast.success("Regions changed")
      onClose()
    } else setSwitched({ stopped, new_addresses: result.new_addresses ?? [], not_served: result.not_served ?? [] })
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
  // The preview of a change that would be refused says so before anything is pressed; the save says it once.
  const refused = switchingKind && needsDomain(preview.error)
  const failed = stopAndSwitch.error ?? save.error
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
            stopped={switched.stopped}
            newAddresses={switched.new_addresses}
            notServed={switched.not_served}
            toOwnServers={selected.kind === "self_hosted"}
            onClose={onClose}
          />
        </DialogContent>
      </Dialog>
    )
  return (
    <RoutingDialog
      title="Tunnels"
      choices={[
        { value: "paperboat", label: ownServer ? "Global nodes" : "Paperboat" },
        { value: "mine", label: "My nodes" },
      ]}
      value={from}
      onValueChange={(next) => {
        reset()
        setFrom(next)
      }}
      busy={busy}
      saving={save.isPending}
      saveDisabled={!ready || refused || Boolean(live?.items.length) || (switchingKind && preview.isPending)}
      error={failed && !liveOf(failed) ? failed : undefined}
      extra={
        live && live.items.length > 0 ? (
          <StopAndSwitch
            items={live.items}
            count={live.count}
            pending={busy}
            onConfirm={() => stopAndSwitch.mutate()}
          />
        ) : live ? (
          <p className="text-sm text-destructive">Stop running tunnels first.</p>
        ) : undefined
      }
      onSave={() => {
        stopAndSwitch.reset()
        save.mutate()
      }}
      onClose={onClose}
    >
      {from === "mine" && mine.data && options.length === 0 && (
        <p className="text-sm text-muted-foreground">Add a node to one of your regions first.</p>
      )}
      {from === "mine" && options.length > 0 && (
        <>
          <RegionChoice
            name="region"
            label="Region"
            automaticFirst
            options={options}
            value={regions[0]}
            onChange={(id) => pick(id ? [id, regions[1] === id ? undefined : regions[1]] : [])}
          />
          {regions[0] && options.length > 1 && (
            <RegionChoice
              name="backup"
              label="Backup region, optional"
              optional
              options={options.filter((region) => region.id !== regions[0])}
              value={regions[1]}
              onChange={(id) => pick([regions[0], id])}
            />
          )}
          {regions[0] && (
            <p className="text-xs text-muted-foreground">
              {regions[1]
                ? "Both regions serve your tunnels. If one goes down, the other keeps them online."
                : "With one region, your tunnels are offline while it is down."}
            </p>
          )}
        </>
      )}
      {switchingKind && (
        <SwitchPreview
          preview={preview.data}
          loading={preview.isPending}
          error={preview.error}
          toOwnServers={selected.kind === "self_hosted"}
          onClose={onClose}
        />
      )}
    </RoutingDialog>
  )
}

/** Where relayed traffic goes: global/Paperboat and your relays (default), only yours, or only global/Paperboat. */
function ChangeRelaysDialog({
  scope,
  current,
  onClose,
}: {
  scope: ReturnType<typeof scopeOf>
  current: RelayMode
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const ownServer = useFeature("own_accounts")
  const labels = relayLabels(ownServer)
  const [mode, setMode] = useShellState<RelayMode>("network/routing-section.tsx:relay-mode", current)
  const save = useMutation({
    mutationFn: () => savePool("relay", scope, { mode }),
    onSuccess: async () => {
      await refreshNetwork(queryClient)
      toast.success(
        mode === "self-hosted-only"
          ? "Relayed traffic uses only your relays"
          : mode === "managed-only"
            ? ownServer
              ? "Relayed traffic uses only global nodes"
              : "Relayed traffic uses only Paperboat"
            : ownServer
              ? "Relayed traffic uses global nodes and yours"
              : "Relayed traffic uses Paperboat and yours",
      )
      onClose()
    },
    onError: (error) => errorToast("Couldn’t change relays", error),
  })
  return (
    <RoutingDialog
      title="Relays"
      choices={[
        { value: "mixed", label: labels.mixed },
        { value: "self-hosted-only", label: labels["self-hosted-only"] },
        { value: "managed-only", label: labels["managed-only"] },
      ]}
      value={mode}
      onValueChange={(next) => {
        save.reset()
        setMode(next)
      }}
      busy={save.isPending}
      saving={save.isPending}
      saveDisabled={mode === current}
      error={save.error}
      onSave={() => save.mutate()}
      onClose={onClose}
    />
  )
}
