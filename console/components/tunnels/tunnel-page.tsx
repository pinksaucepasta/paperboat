"use client"

import {
  CircleNotchIcon,
  PauseIcon,
  PlayIcon,
  ShieldWarningIcon,
  WarningCircleIcon,
} from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useRouter } from "next/navigation"
import { useEffect, useRef } from "react"
import { useApiQuery } from "@/lib/api"
import { toast } from "sonner"
import { addressChangeReason, hostOf, patchTunnel, tunnelHealthQuery, tunnelQuery, type Tunnel } from "@/lib/tunnels"
import { Detail } from "@/components/machine-overview"
import { CrumbLink, Crumb, PageHeader } from "@/components/page-header"
import { Time } from "@/components/time"
import { useTunnelActions } from "@/components/tunnels/tunnel-actions"
import { ChangeAddress } from "@/components/tunnels/tunnel-address"
import { TunnelTitle } from "@/components/tunnels/tunnel-rename"
import { IpRules } from "@/components/tunnels/ip-rules"
import { ShareWithTeam } from "@/components/tunnels/share-with-team"
import { TunnelHostnames } from "@/components/tunnels/tunnel-hostnames"
import { TunnelStatus, tunnelState } from "@/components/tunnels/tunnel-status"
import { TunnelViewers } from "@/components/tunnels/viewer-access"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { DangerZone, Section, SectionHeading } from "@/components/section"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { useRemember } from "@/lib/recents"
import { useShellState } from "@/lib/use-shell-state"
import { AudienceChoice, audiences, isGated, useBrowserGated, type Audience } from "@/components/tunnels/free-browser-gate"
import {
  AudienceRow,
  LinkActions,
  LinkAddress,
  LinkHeader,
  LinkPageSkeleton,
  OnMachine,
} from "@/components/tunnels/link-page"

/**
 * A tunnel's page, laid out like a machine's Overview: who and where it serves, the hostnames
 * it publishes (Cloudflare's "public hostnames"), and deletion.
 */
export function TunnelPage({ id }: { id: string }) {
  const query = useApiQuery(tunnelQuery(id))
  const tunnel = query.data
  useRemember(tunnel && { type: "tunnel", id: tunnel.id, name: tunnel.name, href: `/tunnels/${tunnel.id}` })

  return (
    <>
      <PageHeader>
        <CrumbLink href="/tunnels">Tunnels</CrumbLink>
        {tunnel ? <Crumb>{tunnel.name}</Crumb> : <Skeleton className="my-0.5 h-4 w-24" />}
      </PageHeader>
      <main className="mx-auto flex w-full max-w-6xl flex-1 flex-col gap-10 px-4 py-6 md:px-8 md:py-8">
        {query.isError ? (
          <div className="flex flex-col items-center gap-4 py-24 text-center text-sm text-muted-foreground">
            <ErrorMessage error={query.error} />
            <Button variant="outline" size="sm" render={<Link href="/tunnels" />} nativeButton={false}>
              All tunnels
            </Button>
          </div>
        ) : !tunnel ? (
          <LinkPageSkeleton titled details={["Created", "Expires", "Tunnel ID"]} />
        ) : (
          <Loaded tunnel={tunnel} />
        )}
      </main>
    </>
  )
}

function Loaded({ tunnel }: { tunnel: Tunnel }) {
  const router = useRouter()
  const { toggle, paused, dialogs, openDelete } = useTunnelActions(tunnel, { onDeleted: () => router.push("/tunnels") })

  return (
    <>
      <LinkHeader
        title={<TunnelTitle tunnel={tunnel} />}
        link={<AddressValue tunnel={tunnel} />}
        state={
          <>
            <TunnelStatus tunnel={tunnel} />
            <OnMachine id={tunnel.created_by_host_id} tab="tunnels" />
            {tunnel.expires_at && (
              <>
                <span aria-hidden>·</span>
                <span>
                  ends <Time iso={tunnel.expires_at} relative />
                </span>
              </>
            )}
          </>
        }
      >
        <Button variant="secondary" size="lg" onClick={() => toggle.mutate()} disabled={toggle.isPending}>
          {paused ? <PlayIcon data-icon="inline-start" /> : <PauseIcon data-icon="inline-start" />}
          {paused ? "Resume" : "Pause"}
        </Button>
        <LinkActions href={tunnel.stable_endpoint} />
      </LinkHeader>

      <HealthNotice tunnel={tunnel} />
      <FloodNotice tunnel={tunnel} />

      <TunnelHostnames tunnel={tunnel} />

      <Section title="Who can open it">
        <AccessValue tunnel={tunnel} />
        <TunnelViewers tunnel={tunnel} />
      </Section>

      <IpRules kind="tunnel" id={tunnel.id} />

      <ShareWithTeam
        kind="tunnel"
        id={tunnel.id}
        ownerTeam={tunnel.owner_team_id}
        attached={tunnel.attached_team_ids}
      />

      <section className="flex flex-col gap-3">
        <SectionHeading title="Details" />
        <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
          <Detail label="Created">
            <Time iso={tunnel.created_at} />
          </Detail>
          <Detail label="Expires">{tunnel.expires_at ? <Time iso={tunnel.expires_at} /> : "Never"}</Detail>
          <Detail label="Tunnel ID" mono copy={tunnel.id}>
            {tunnel.id}
          </Detail>
        </dl>
      </section>

      <DangerZone
        title="Delete tunnel"
        description="Its address and public hostnames stop working for good."
        action="Delete"
        onAction={openDelete}
      />
      {dialogs}
    </>
  )
}

/**
 * When a running tunnel isn't healthy, the server's own explanation and the fix it suggests.
 * Paused is a choice, not a problem, so it gets no notice.
 */
function HealthNotice({ tunnel }: { tunnel: Tunnel }) {
  const problem = tunnel.desired_state === "active" && !tunnelState(tunnel).healthy
  const health = useApiQuery({ ...tunnelHealthQuery(tunnel.id), enabled: problem })
  if (!problem || !health.data || health.data.overall_code === "ready") return null
  return (
    <div className="flex items-start gap-3 rounded-lg bg-surface p-4 text-sm">
      <WarningCircleIcon weight="fill" className="mt-0.5 size-4 shrink-0 text-destructive" />
      <div className="flex min-w-0 flex-col gap-0.5">
        <p className="font-medium">{health.data.summary}</p>
        {health.data.repair_action && <p className="text-muted-foreground">{health.data.repair_action}</p>}
      </div>
    </div>
  )
}

/** Traffic Paperboat's edge refused to protect the edge from floods; nothing shows while there is none. */
function FloodNotice({ tunnel }: { tunnel: Tunnel }) {
  const flood = useApiQuery(tunnelHealthQuery(tunnel.id)).data?.flood_protection
  if (!flood) return null
  return (
    <div className="flex items-start gap-3 rounded-lg bg-surface p-4 text-sm" data-flood-protection>
      <ShieldWarningIcon className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
      <div className="flex min-w-0 flex-col gap-0.5">
        <p className="font-medium">
          {flood.refused} {flood.refused === 1 ? "request" : "requests"} refused since <Time iso={flood.since} />
        </p>
        <p className="text-muted-foreground">{flood.summary}</p>
      </div>
    </div>
  )
}

/** The managed address and its pencil, with how a move to a new one is going. */
function AddressValue({ tunnel }: { tunnel: Tunnel }) {
  const change = tunnel.address_change
  useAddressMoveDone(tunnel)
  return (
    <div className="flex min-w-0 flex-col gap-1" data-address-change={change?.state ?? "none"}>
      <div className="flex min-w-0 items-center gap-1">
        <LinkAddress href={tunnel.stable_endpoint} />
        <ChangeAddress tunnel={tunnel} disabled={change?.state === "moving"} />
      </div>
      {change?.state === "moving" && (
        <p className="flex items-center gap-1.5 text-sm text-muted-foreground" role="status">
          <CircleNotchIcon className="size-3.5 shrink-0 animate-spin" aria-hidden />
          <span className="min-w-0 break-words">
            Moving to <span className="font-mono text-code">{change.hostname}</span>… The current address keeps working
            until the new one is ready.
          </span>
        </p>
      )}
      {change?.state === "failed" && (
        <p className="flex items-start gap-1.5 text-sm text-destructive" role="alert">
          <WarningCircleIcon className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0 break-words">
            Moving to <span className="font-mono text-code">{change.hostname}</span> failed.{" "}
            {addressChangeReason(change.reason_code)} The address is unchanged.
          </span>
        </p>
      )}
    </div>
  )
}

/** Says once that a move finished: the tunnel was moving, and now has its new address. */
function useAddressMoveDone(tunnel: Tunnel) {
  const before = useRef<{ moving: string | null; host: string }>({ moving: null, host: hostOf(tunnel.stable_endpoint) })
  const host = hostOf(tunnel.stable_endpoint)
  const moving = tunnel.address_change?.state === "moving" ? tunnel.address_change.hostname : null
  useEffect(() => {
    const previous = before.current
    if (previous.moving && !moving && host !== previous.host) {
      toast.success("Address changed", { description: `The tunnel is now at ${host}.` })
    }
    before.current = { moving, host }
  }, [moving, host])
}

/** Who can open the tunnel; opening it up asks first. */
function AccessValue({ tunnel }: { tunnel: Tunnel }) {
  const queryClient = useQueryClient()
  const workspaceGated = useBrowserGated()
  // The server's own answer for this tunnel; for a private one, whether making it public would be gated.
  const gated = isGated(tunnel) || (tunnel.access_mode !== "public" && !tunnel.owner_team_id && workspaceGated)
  const [confirmPublic, setConfirmPublic] = useShellState("tunnels/tunnel-page.tsx:confirmPublic", false)
  const save = useMutation({
    mutationFn: (mode: Tunnel["access_mode"]) => patchTunnel(tunnel, { access_mode: mode }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ["tunnel", tunnel.id] })
      await queryClient.invalidateQueries({ queryKey: ["tunnels"] })
    },
    onError: (error) => errorToast("Couldn’t change who can open it", error),
  })
  const choose = (mode: Audience) => {
    if (mode === tunnel.access_mode) return
    if (mode === "public") setConfirmPublic(true)
    else save.mutate("private")
  }
  const options = audiences(gated)
  return (
    <>
      <AudienceRow
        {...options[tunnel.access_mode]}
        choice={
          <AudienceChoice
            name="tunnel"
            value={tunnel.access_mode}
            gated={gated}
            onChange={choose}
            disabled={save.isPending}
            upgradeUrl={tunnel.upgrade_url}
          />
        }
      />
      <AlertDialog open={confirmPublic} onOpenChange={setConfirmPublic}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {gated ? `Open ${tunnel.name} to APIs and webhooks?` : `Make ${tunnel.name} public?`}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {gated
                ? `APIs and webhooks reach ${hostOf(tunnel.stable_endpoint)} without signing in. In a browser, only you can open it.`
                : `Anyone with ${hostOf(tunnel.stable_endpoint)} can reach this service without signing in. Only the app’s own login protects it.`}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={() => save.mutate("public")}>{gated ? "Open" : "Make public"}</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  )
}
