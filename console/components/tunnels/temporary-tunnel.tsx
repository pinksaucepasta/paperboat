"use client"

import { MagnifyingGlassIcon, PushPinIcon, StopIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { canMakePermanent, hostOf, isRouting, originLabel, type TemporaryTunnel } from "@/lib/tunnels"
import { BindingDns } from "@/components/domains/dns-records"
import { Detail } from "@/components/machine-overview"
import { Section, SectionHeading } from "@/components/section"
import { Time } from "@/components/time"
import { AccessKeys } from "@/components/tunnels/access-keys"
import { AccessValue } from "@/components/tunnels/access-value"
import { StopTunnel } from "@/components/tunnels/temporary-actions"
import { ended, endedAt, TemporaryStatus } from "@/components/tunnels/tunnel-status"
import { MakePermanentDialog } from "@/components/tunnels/make-permanent"
import { IpRules } from "@/components/tunnels/ip-rules"
import { ShareWithTeam } from "@/components/tunnels/share-with-team"
import { ViewerAccess } from "@/components/tunnels/viewer-access"
import { Button } from "@/components/ui/button"
import { useShellState } from "@/lib/use-shell-state"
import { useNow } from "@/lib/use-now"
import { isGated } from "@/components/tunnels/free-browser-gate"
import { LinkActions, LinkAddress, LinkHeader, OnMachine } from "@/components/tunnels/link-page"

const domainStates: Record<string, string> = {
  ready: "Ready",
  conflict: "Needs attention",
  dns_error: "Needs attention",
  tls_error: "Needs attention",
  expired: "Expired",
  quarantined: "Blocked",
}

/** What a temporary tunnel's page has: its link and state, what can be done with it, who can open it, and the facts. */
export function TemporaryTunnelDetails({ tunnel }: { tunnel: TemporaryTunnel }) {
  const now = useNow(30_000)
  const over = ended(tunnel, now)
  const host = hostOf(tunnel.stable_endpoint)
  const isPublic = tunnel.access_mode === "public"
  const [stopping, setStopping] = useShellState("tunnels/temporary-tunnel.tsx:stopping", false)
  const [keeping, setKeeping] = useShellState("tunnels/temporary-tunnel.tsx:keeping", false)
  const domains = Boolean(tunnel.domains?.length) && (
    <Section title="Domains">
      {tunnel.domains!.map((domain) => (
        <div
          key={domain.id}
          className="flex min-h-12 items-center justify-between gap-4 border-b border-divider text-sm"
        >
          {over ? (
            <span className="min-w-0 truncate font-mono text-code text-muted-foreground">{domain.hostname}</span>
          ) : (
            <LinkAddress href={`https://${domain.hostname}`} className="text-code" />
          )}
          <span className="flex shrink-0 items-center gap-3 text-muted-foreground">
            <BindingDns hostname={domain.hostname} />
            {domainStates[domain.state] ?? "Setting up"}
          </span>
        </div>
      ))}
    </Section>
  )
  return (
    <>
      <LinkHeader
        link={
          <h1 className="text-xl font-semibold">
            {over || !host ? (
              <span className="font-mono break-all text-muted-foreground">{host || "Ended tunnel"}</span>
            ) : (
              <LinkAddress href={tunnel.stable_endpoint} />
            )}
          </h1>
        }
        state={
          <>
            {over ? "Ended" : <TemporaryStatus tunnel={tunnel} />}
            <span aria-hidden>·</span>
            <span>
              <span className="font-mono text-code">{originLabel(tunnel.target)}</span>{" "}
              <OnMachine id={tunnel.created_by_host_id} />
            </span>
            {!over && (
              <>
                <span aria-hidden>·</span>
                <span>
                  {tunnel.expires_at ? (
                    <>
                      ends <Time iso={tunnel.expires_at} relative />
                    </>
                  ) : (
                    "until stopped"
                  )}
                </span>
              </>
            )}
          </>
        }
      >
        {!over && (
          <>
            <Button variant="secondary" size="lg" onClick={() => setStopping(true)}>
              <StopIcon data-icon="inline-start" />
              Stop
            </Button>
            {canMakePermanent(tunnel) && (
              <Button variant="secondary" size="lg" onClick={() => setKeeping(true)}>
                <PushPinIcon data-icon="inline-start" />
                Make permanent
              </Button>
            )}
            <Button
              variant="secondary"
              size="lg"
              render={<Link href={`/tunnels/${encodeURIComponent(tunnel.id)}/inspect`} />}
              nativeButton={false}
            >
              <MagnifyingGlassIcon data-icon="inline-start" />
              See requests
            </Button>
            <LinkActions href={tunnel.stable_endpoint} />
            <StopTunnel tunnel={tunnel} open={stopping} onOpenChange={setStopping} />
            {keeping && <MakePermanentDialog tunnel={tunnel} onClose={() => setKeeping(false)} />}
          </>
        )}
      </LinkHeader>

      {domains}

      {!over && (
        <Section title="Who can open it">
          <AccessValue link={tunnel} />
          {isRouting(tunnel) && (
            <ViewerAccess
              target={{ id: tunnel.id, routeId: tunnel.lease.route_id }}
              teamOwned={Boolean(tunnel.owner_team_id)}
              publicResource={isPublic}
              gated={isGated(tunnel)}
            />
          )}
        </Section>
      )}

      {!over && <AccessKeys link={tunnel} />}

      {!over && <IpRules id={tunnel.id} />}

      {!over && <ShareWithTeam id={tunnel.id} ownerTeam={tunnel.owner_team_id} attached={tunnel.attached_team_ids} />}

      <section className="flex flex-col gap-3">
        <SectionHeading title="Details" />
        <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
          <Detail label="Forwards to" mono>
            {originLabel(tunnel.target)}
          </Detail>
          <Detail label="Created"><Time iso={tunnel.created_at} /></Detail>
          <Detail label={over ? "Ended" : "Ends"}>
            {over ? (
              <Time iso={endedAt(tunnel)} />
            ) : tunnel.expires_at ? (
              <Time iso={tunnel.expires_at} />
            ) : (
              "When stopped"
            )}
          </Detail>
          <Detail label="ID" mono copy={tunnel.id}>
            {tunnel.id}
          </Detail>
        </dl>
      </section>
    </>
  )
}
