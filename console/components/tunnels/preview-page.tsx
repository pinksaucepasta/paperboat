"use client"

import { MagnifyingGlassIcon, PushPinIcon, StopIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useRouter } from "next/navigation"
import { useEffect } from "react"
import { useApiQuery } from "@/lib/api"
import { canMakePermanent, hostOf, isRouting, originLabel, previewPoll, previewQuery, type Preview } from "@/lib/tunnels"
import { BindingDns } from "@/components/domains/dns-records"
import { Detail } from "@/components/machine-overview"
import { CrumbLink, Crumb, PageHeader } from "@/components/page-header"
import { Section, SectionHeading } from "@/components/section"
import { Time } from "@/components/time"
import { AccessKeys } from "@/components/tunnels/access-keys"
import { AccessValue } from "@/components/tunnels/access-value"
import { ended, PreviewStatus, StopPreview } from "@/components/tunnels/preview-list"
import { MakePermanentDialog } from "@/components/tunnels/make-permanent"
import { IpRules } from "@/components/tunnels/ip-rules"
import { ShareWithTeam } from "@/components/tunnels/share-with-team"
import { ViewerAccess } from "@/components/tunnels/viewer-access"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { useRemember } from "@/lib/recents"
import { useShellState } from "@/lib/use-shell-state"
import { useNow } from "@/lib/use-now"
import { ErrorMessage } from "@/components/error-reference"
import { isGated } from "@/components/tunnels/free-browser-gate"
import {
  LinkActions,
  LinkAddress,
  LinkHeader,
  LinkPageSkeleton,
  OnMachine,
} from "@/components/tunnels/link-page"

/** A preview's page: its link and state, what can be done with it, who can open it, and the facts. */
export function PreviewPage({ id }: { id: string }) {
  const query = useApiQuery({ ...previewQuery(id), refetchInterval: previewPoll(10_000) })
  // Made permanent: its page is the tunnel's now, and a bookmark of this one leads there.
  const router = useRouter()
  const tunnel = query.data?.tunnel_id
  useEffect(() => {
    if (tunnel) router.replace(`/tunnels/${encodeURIComponent(tunnel)}`)
  }, [router, tunnel])
  const preview = tunnel ? undefined : query.data
  useRemember(
    preview && {
      type: "preview",
      id: preview.id,
      name: hostOf(preview.endpoint) || "Preview",
      href: `/previews/${preview.id}`,
    },
  )
  return (
    <>
      <PageHeader lists={2}>
        <CrumbLink href="/tunnels">Tunnels</CrumbLink>
        <CrumbLink href="/previews">Previews</CrumbLink>
        {preview ? <Crumb>{hostOf(preview.endpoint) || "Preview"}</Crumb> : <Skeleton className="my-0.5 h-4 w-24" />}
      </PageHeader>
      <main className="mx-auto flex w-full max-w-6xl flex-1 flex-col gap-10 px-4 py-6 md:px-8 md:py-8">
        {query.isError ? (
          <div className="flex flex-col items-center gap-4 py-24 text-center text-sm text-muted-foreground">
            <ErrorMessage error={query.error} />
            <Button variant="outline" size="sm" render={<Link href="/previews" />} nativeButton={false}>
              All previews
            </Button>
          </div>
        ) : !preview ? (
          <LinkPageSkeleton details={["Forwards to", "Created", "Ends", "ID"]} />
        ) : (
          <Loaded preview={preview} />
        )}
      </main>
    </>
  )
}

const domainStates: Record<string, string> = {
  ready: "Ready",
  conflict: "Needs attention",
  dns_error: "Needs attention",
  tls_error: "Needs attention",
  expired: "Expired",
  quarantined: "Blocked",
}

function Loaded({ preview }: { preview: Preview }) {
  const now = useNow(30_000)
  const over = ended(preview, now)
  const host = hostOf(preview.endpoint)
  const isPublic = preview.access_mode === "public"
  const [stopping, setStopping] = useShellState("tunnels/preview-page.tsx:stopping", false)
  const [keeping, setKeeping] = useShellState("tunnels/preview-page.tsx:keeping", false)
  const domains = preview.domains.length > 0 && (
    <Section title="Domains">
      {preview.domains.map((domain) => (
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
              <span className="font-mono break-all text-muted-foreground">{host || "Preview"}</span>
            ) : (
              <LinkAddress href={preview.endpoint} />
            )}
          </h1>
        }
        state={
          <>
            {over ? "Ended" : <PreviewStatus preview={preview} />}
            <span aria-hidden>·</span>
            <span>
              <span className="font-mono text-code">{originLabel(preview.target)}</span>{" "}
              <OnMachine id={preview.owner_machine_id} tab="previews" />
            </span>
            {!over && (
              <>
                <span aria-hidden>·</span>
                <span>
                  {preview.user_deadline ? (
                    <>
                      ends <Time iso={preview.user_deadline} relative />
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
            {canMakePermanent(preview) && (
              <Button variant="secondary" size="lg" onClick={() => setKeeping(true)}>
                <PushPinIcon data-icon="inline-start" />
                Make permanent
              </Button>
            )}
            <Button
              variant="secondary"
              size="lg"
              render={<Link href={`/previews/${encodeURIComponent(preview.id)}/inspect`} />}
              nativeButton={false}
            >
              <MagnifyingGlassIcon data-icon="inline-start" />
              See requests
            </Button>
            <LinkActions href={preview.endpoint} />
            <StopPreview preview={preview} open={stopping} onOpenChange={setStopping} />
            {keeping && <MakePermanentDialog preview={preview} onClose={() => setKeeping(false)} />}
          </>
        )}
      </LinkHeader>

      {domains}

      {!over && (
        <Section title="Who can open it">
          <AccessValue link={preview} />
          {preview.route_id && isRouting(preview) && (
            <ViewerAccess
              target={{ kind: "preview", id: preview.id, routeId: preview.route_id }}
              teamOwned={Boolean(preview.owner_team_id)}
              publicResource={isPublic}
              gated={isGated(preview)}
            />
          )}
        </Section>
      )}

      {!over && <AccessKeys link={preview} />}

      {!over && <IpRules kind="preview" id={preview.id} />}

      {!over && <ShareWithTeam kind="preview" id={preview.id} ownerTeam={preview.owner_team_id} attached={preview.attached_team_ids} />}

      <section className="flex flex-col gap-3">
        <SectionHeading title="Details" />
        <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
          <Detail label="Forwards to" mono>
            {originLabel(preview.target)}
          </Detail>
          <Detail label="Created">{preview.created_at ? <Time iso={preview.created_at} /> : undefined}</Detail>
          <Detail label={over ? "Ended" : "Ends"}>
            {over ? (
              <Time iso={preview.last_renewed_at ?? preview.user_deadline ?? preview.lease_deadline} />
            ) : preview.user_deadline ? (
              <Time iso={preview.user_deadline} />
            ) : (
              "When stopped"
            )}
          </Detail>
          <Detail label="ID" mono copy={preview.id}>
            {preview.id}
          </Detail>
        </dl>
      </section>
    </>
  )
}
