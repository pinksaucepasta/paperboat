"use client"

import { useMemo } from "react"
import { DataTable } from "@/components/data-table"
import { machineHref, RecordLink, teamHref, userHref } from "@/components/links"
import { ListToolbar, SearchField } from "@/components/list-toolbar"
import { Page } from "@/components/page"
import { Time } from "@/components/time"
import { Input } from "@/components/ui/input"
import { Mono, StatusBadge } from "@/components/values"
import { useApiQuery, type Data } from "@/lib/api"
import { useCursorList } from "@/lib/paging"
import { useUrlParam, useUrlSearch } from "@/lib/url-state"

type Event = Data<"/v1/admin/audit">["events"][number]

/** An <input type=datetime-local> value to RFC 3339 UTC, or "" when empty or unparsable. */
function toRfc3339(local: string): string {
  const parsed = Date.parse(local)
  return Number.isNaN(parsed) ? "" : new Date(parsed).toISOString()
}

/** The record a resource id names, when the panel has a page for it. */
function resourceHref(id: string): string | undefined {
  if (id.startsWith("usr_")) return userHref(id)
  if (id.startsWith("team_")) return teamHref(id)
  if (id.startsWith("host")) return machineHref(id)
}

function Resource({ event: e }: { event: Event }) {
  const href = e.resource_id ? resourceHref(e.resource_id) : undefined
  return (
    <span className="flex min-w-0 flex-col">
      <span className="truncate text-xs text-muted-foreground">{e.resource_type.replaceAll("_", " ")}</span>
      {e.resource_id && (href ? <RecordLink mono href={href}>{e.resource_id}</RecordLink> : <Mono>{e.resource_id}</Mono>)}
    </span>
  )
}

export default function AuditPage() {
  const [typedActor, setActor, actor] = useUrlSearch("actor")
  const [typedEventType, setEventType, eventType] = useUrlSearch("event_type")
  const [typedResourceType, setResourceType, resourceType] = useUrlSearch("resource_type")
  const [typedResourceId, setResourceId, resourceId] = useUrlSearch("resource_id")
  const [outcome, setOutcome] = useUrlParam("outcome")
  const [since, setSince] = useUrlParam("since")
  const [until, setUntil] = useUrlParam("until")
  const filters = useMemo(
    () => ({ actor, event_type: eventType, resource_type: resourceType, resource_id: resourceId, outcome, since: toRfc3339(since), until: toRfc3339(until) }),
    [actor, eventType, resourceType, resourceId, outcome, since, until],
  )
  const list = useCursorList<Data<"/v1/admin/audit">>("/v1/admin/audit", filters)
  const operators = useApiQuery<Data<"/v1/admin/operators">>(["operators", "names"], "/v1/admin/operators?limit=100")
  const emails = new Map((operators.data?.operators ?? []).map((o) => [o.id, o.email]))
  return (
    <Page title="Audit log">
      <div className="flex flex-col gap-3">
        <ListToolbar
          search={{ placeholder: "User, team, machine or other id", value: typedResourceId, onChange: setResourceId }}
          filters={[{ key: "outcome", label: "Outcome", value: outcome, onChange: (v) => setOutcome(v ?? ""), options: { changed: "Changed", unchanged: "Unchanged", uncertain: "Uncertain" } }]}
        />
        <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-5">
          <Field label="Actor"><SearchField placeholder="Actor id" value={typedActor} onChange={setActor} /></Field>
          <Field label="Event"><SearchField placeholder="Exact event type" value={typedEventType} onChange={setEventType} /></Field>
          <Field label="Resource type"><SearchField placeholder="Exact type" value={typedResourceType} onChange={setResourceType} /></Field>
          <Field label="From"><Input aria-label="From date" type="datetime-local" className="h-8" value={since} onChange={(e) => setSince(e.target.value)} /></Field>
          <Field label="Until"><Input aria-label="Until date" type="datetime-local" className="h-8" value={until} onChange={(e) => setUntil(e.target.value)} /></Field>
        </div>
        <DataTable
          what="audit events"
          list={list}
          rows={(d) => d.events}
          rowKey={(e) => e.id}
          empty="No events match."
          columns={[
            { header: "When", cell: (e) => <Time iso={e.created_at} /> },
            { header: "Actor", className: "hidden md:table-cell", cell: (e) => (e.actor_user_id ? (emails.get(e.actor_user_id) ?? <Mono>{e.actor_user_id}</Mono>) : <span className="inline-block first-letter:uppercase">{e.actor_type}</span>) },
            { header: "Event", cell: (e) => <Mono>{e.event_type}</Mono> },
            { header: "Resource", className: "hidden md:table-cell", cell: (e) => <Resource event={e} /> },
            { header: "Outcome", className: "hidden sm:table-cell", cell: (e) => (e.outcome ? <StatusBadge state={e.outcome} /> : "—") },
            { header: "Request", className: "hidden xl:table-cell", cell: (e) => (e.request_id ? <Mono>{e.request_id}</Mono> : "—") },
          ]}
        />
      </div>
    </Page>
  )
}

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <span className="text-xs text-muted-foreground" aria-hidden>{label}</span>
      {children}
    </div>
  )
}
