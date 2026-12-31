"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { workspaceHref } from "@/components/links"
import { errorToastOf } from "@/components/error-reference"
import { Panel } from "@/components/page"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { operatorAction, useApiQuery, useCan, type Data } from "@/lib/api"
import { useKeptRows } from "@/components/kept"
import { useCount } from "@/lib/last-count"
import { idempotencyKey } from "@/lib/request"
import { count } from "@/lib/format"
import { ArrowSquareOutIcon } from "@phosphor-icons/react"
import { TextSkeleton } from "@/components/skeletons"
import { Skeleton } from "@/components/ui/skeleton"

const row = "flex min-h-14 items-center gap-3 border-b border-divider py-2 text-sm"

/** The part of the server's status this page needs: the signed release files, which machines refuse once they expire. */
type Status = {
  dimensions: { release_metadata?: { status: "healthy" | "degraded" | "failed"; code: string; since?: string } }
}

/** What renews the files that expire (release_metadata_expiring_<role>_<role>, server/internal/releases/expiry.go). */
function renewal(code: string): string {
  if (code.includes("root")) return "The main signing key must be renewed by hand, with the key that is kept offline."
  if (code.includes("targets")) return "Publish a release: that renews them."
  return "They should renew by themselves every 6 hours. Open GitHub Actions and run “TUF metadata refresh”."
}

/** Mails, jobs and payments that gave up, and release files nobody renewed: they wait for a person; `empty`, or nothing, when there are none. */
export function StuckWork({ empty }: { empty?: string }) {
  const operate = useCan("operate")
  const billing = useCan("billing")
  const mailsRead = useApiQuery<Data<"/v1/admin/transactional-mails">>(
    ["failed-mails"],
    operate ? "/v1/admin/transactional-mails?limit=20" : null,
    60_000,
  )
  const jobsRead = useApiQuery<Data<"/v1/admin/control-operations">>(
    ["stuck-jobs"],
    operate ? "/v1/admin/control-operations?state=dead_letter&limit=20" : null,
    60_000,
  )
  const paymentsRead = useApiQuery<Data<"/v1/admin/billing/workspace-operations">>(
    ["stuck-payments"],
    billing ? "/v1/admin/billing/workspace-operations?state=uncertain&limit=20" : null,
    60_000,
  )
  const status = useApiQuery<Status>(["server-status"], operate ? "/v1/admin/status" : null, 60_000)
  const [mails, jobs, payments] = [mailsRead.data, jobsRead.data, paymentsRead.data]
  const files = status.data?.dimensions.release_metadata
  const expiring = files && files.status !== "healthy" ? files : undefined
  const total = (mails?.total ?? 0) + (jobs?.total ?? 0) + (payments?.total ?? 0)
  // One list, drawn when all of it is known.
  const loading = [mailsRead, jobsRead, paymentsRead, status].some((read) => read.isLoading)
  const rows = useCount("waiting", loading ? undefined : Math.min(total, 60) + (expiring ? 1 : 0))
  const [list, heightOf] = useKeptRows("waiting", !loading)
  if (loading && rows > 0)
    return (
      <Panel title="Waiting for you">
        <ul className="border-t border-divider">
          {Array.from({ length: rows }, (_, n) => (
            <li key={n} className={row} style={{ height: heightOf(n) }}>
              <div className="min-w-0 flex-1">
                <TextSkeleton className="w-48" />
                <TextSkeleton line="text-xs" className="w-32" />
              </div>
              <Skeleton className="h-8 w-16" />
            </li>
          ))}
        </ul>
      </Panel>
    )
  if (loading) return null
  if (total === 0 && !expiring)
    return mails && jobs && empty ? <p className="py-12 text-center text-sm text-muted-foreground">{empty}</p> : null
  const shown = (mails?.items.length ?? 0) + (jobs?.items.length ?? 0) + (payments?.items.length ?? 0)
  return (
    <Panel title="Waiting for you">
      <ul ref={list} className="border-t border-divider" data-stuck={total}>
        {expiring && (
          <li className={row}>
            <Text
              title={expiring.status === "failed" ? "Machines can’t update" : "Updates will stop soon"}
              tried={
                expiring.since ? (
                  <>
                    The release files’ signatures {expiring.status === "failed" ? "ran out" : "run out"}{" "}
                    <Time iso={expiring.since} relative />. {renewal(expiring.code)}
                  </>
                ) : (
                  "The release files’ signatures can’t be read. Publish a release to make them again."
                )
              }
            />
          </li>
        )}
        {payments?.items.map((o) => (
          <li key={o.id} className={row}>
            <Text title="A payment needs a decision" tried={<Time iso={o.created_at} relative />} />
            <Button variant="outline" nativeButton={false} render={<Link href={workspaceHref(o.workspace_id)} />}>
              <ArrowSquareOutIcon data-icon="inline-start" />
              Open customer
            </Button>
          </li>
        ))}
        {mails?.items.map((m) => (
          <Retry
            key={m.id}
            id={m.id}
            path={`/v1/admin/transactional-mails/${encodeURIComponent(m.id)}/redrive`}
            title={m.invitation_id ? "A team invitation could not be mailed" : "A mail could not be sent"}
            attempts={m.attempts}
            at={m.created_at}
          />
        ))}
        {jobs?.items.map((o) => (
          <Retry
            key={o.id}
            id={o.id}
            path={`/v1/admin/control-operations/${encodeURIComponent(o.id)}/recover`}
            title={`A job stopped: ${o.type.replaceAll(/[._]/g, " ")}`}
            attempts={o.attempts}
            at={o.created_at}
          />
        ))}
        {total > shown && <li className="py-3 text-sm text-muted-foreground">{total - shown} more</li>}
      </ul>
    </Panel>
  )
}

function Text({ title, tried }: { title: string; tried: React.ReactNode }) {
  return (
    <span className="flex min-w-0 flex-1 flex-col">
      <span className="font-medium">{title}</span>
      <span className="text-xs text-muted-foreground">{tried}</span>
    </span>
  )
}

function Retry({
  id,
  path,
  title,
  attempts,
  at,
}: {
  id: string
  path: string
  title: string
  attempts: number
  at: string
}) {
  const client = useQueryClient()
  const retry = useMutation({
    mutationFn: () => operatorAction("POST", path, { target: id, key: idempotencyKey() }),
    onSuccess: () => client.invalidateQueries(),
    onError: errorToastOf,
  })
  return (
    <li className={row} data-retry={id}>
      <Text
        title={title}
        tried={
          <>
            {count(attempts, "try", "tries")}, first <Time iso={at} relative />
          </>
        }
      />
      <Button variant="outline" disabled={retry.isPending} onClick={() => retry.mutate()}>
        {retry.isPending ? "Retrying…" : "Retry"}
      </Button>
    </li>
  )
}
