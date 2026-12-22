"use client"

import { CaretRightIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { Panel } from "@/components/page"
import { Skeleton } from "@/components/ui/skeleton"
import { useApiQuery, type Data } from "@/lib/api"
import { openAlerts } from "@/lib/host-health"
import { useNow } from "@/lib/use-now"
import { cn } from "@/lib/utils"

type Item = { key: string; href: string; count: number; text: string; detail?: string; bad?: boolean }

const plural = (n: number, one: string, many = `${one}s`) => (n === 1 ? one : many)
const of = (rows: { state: string; count: number }[], state: string) => rows.find((r) => r.state === state)?.count ?? 0

/**
 * What an operator should act on now, worst first, each line opening the list behind it. Counts come from the
 * overview the page already reads, the alerts the sidebar already reads, and three one-row queries.
 */
export function Attention({ overview }: { overview?: Data<"/v1/admin/overview"> }) {
  const health = useApiQuery<Data<"/v1/admin/host-health">>(["admin-host-health"], "/v1/admin/host-health", 60_000)
  const abuse = useApiQuery<Data<"/v1/admin/abuse-reports">>(["attention", "abuse"], "/v1/admin/abuse-reports?status=open&limit=1", 60_000)
  const capacity = useApiQuery<Data<"/v1/admin/infrastructure/capacity">>(["attention", "capacity"], "/v1/admin/infrastructure/capacity?limit=1", 60_000)
  const uncertain = useApiQuery<Data<"/v1/admin/billing/workspace-operations">>(["attention", "billing"], "/v1/admin/billing/workspace-operations?state=uncertain&limit=1", 60_000)
  const now = useNow()
  const failed = [health, abuse, capacity, uncertain].some((q) => q.isError)
  const loading = !overview || [health, abuse, capacity, uncertain].some((q) => q.isPending)
  const all: Item[] = [
    ...openAlerts(health.data?.reports, now).map((a) => ({ key: a.id, href: "/health", count: 0, text: a.title, detail: a.body, bad: a.level === "critical" })),
    { key: "abuse", href: "/abuse", count: abuse.data?.total ?? 0, text: plural(abuse.data?.total ?? 0, "open abuse report"), bad: true },
    { key: "capacity", href: "/health?tab=capacity", count: capacity.data?.summary.attention ?? 0, text: `${plural(capacity.data?.summary.attention ?? 0, "node")} over a capacity warning` },
    { key: "dead-letter", href: "/health?tab=queues&state=dead_letter", count: of(overview?.control_operations ?? [], "dead_letter"), text: plural(of(overview?.control_operations ?? [], "dead_letter"), "dead-lettered operation"), bad: true },
    { key: "mail", href: "/health?tab=queues", count: of(overview?.transactional_mail ?? [], "failed"), text: plural(of(overview?.transactional_mail ?? [], "failed"), "undelivered email") },
    { key: "uncertain", href: "/billing?tab=operations&state=uncertain", count: uncertain.data?.total ?? 0, text: plural(uncertain.data?.total ?? 0, "billing operation with an unknown outcome", "billing operations with an unknown outcome") },
    { key: "past-due", href: "/billing?state=past_due", count: of(overview?.billing_workspaces ?? [], "past_due"), text: `${plural(of(overview?.billing_workspaces ?? [], "past_due"), "workspace")} past due` },
    { key: "relays", href: "/infrastructure?tab=relays", count: overview?.relays_stale ?? 0, text: plural(overview?.relays_stale ?? 0, "relay not reporting", "relays not reporting"), bad: true },
    { key: "machines", href: "/machines?stale=true", count: overview?.hosts_stale ?? 0, text: plural(overview?.hosts_stale ?? 0, "stale machine") },
  ]
  const items = all.filter((i) => i.count > 0 || i.detail !== undefined)
  return (
    <Panel title="Needs attention">
      {items.length === 0 ? (
        loading && !failed ? (
          <Skeleton className="h-11 w-full" />
        ) : (
          <p className="text-sm text-muted-foreground" data-attention="clear">{failed ? "Couldn’t check everything." : "Nothing needs you right now."}</p>
        )
      ) : (
        <ul className="border-t border-divider text-sm" data-attention={items.length}>
          {items.map((i) => (
            <li key={i.key} className="border-b border-divider">
              <Link href={i.href} data-attention-item={i.key} className="flex min-h-11 items-center gap-3 rounded-sm py-2 outline-none hover:bg-muted/40 focus-visible:ring-2 focus-visible:ring-ring/30">
                <span className={cn("size-1.5 shrink-0 rounded-full", i.bad ? "bg-destructive" : "bg-amber-500")} aria-hidden />
                <span className="flex min-w-0 flex-1 flex-col">
                  <span>
                    {i.count > 0 && <span className="tabular-nums">{i.count} </span>}
                    {i.text}
                  </span>
                  {i.detail && <span className="text-muted-foreground">{i.detail}</span>}
                </span>
                <CaretRightIcon className="size-4 shrink-0 text-muted-foreground" />
              </Link>
            </li>
          ))}
        </ul>
      )}
      {failed && items.length > 0 && <p role="alert" className="text-sm text-destructive">Some checks couldn’t be loaded.</p>}
    </Panel>
  )
}
