"use client"

import { CopyText } from "@/components/copy-button"
import { use } from "react"
import { ErrorBlock } from "@/components/error-block"
import { AuditLink, RecordLink, teamHref, userHref } from "@/components/links"
import { Facts, ObjectTitle, Page } from "@/components/page"
import { Time } from "@/components/time"
import { Skeleton } from "@/components/ui/skeleton"
import { StatusBadge } from "@/components/values"
import { useApiQuery, useOperator, type Data } from "@/lib/api"
import { formatPlatform } from "@/lib/format"

type Machine = Data<"/v1/admin/machines/{machine_id}">
type Account = Data<"/v1/admin/accounts/{account_id}">

const words = (value: string) => <span className="inline-block first-letter:uppercase">{value.replaceAll("_", " ")}</span>

export default function MachinePage({ params }: { params: Promise<{ id: string }> }) {
  const { id } = use(params)
  const machine = useApiQuery<Machine>(["machine", id], `/v1/admin/machines/${encodeURIComponent(id)}`)
  const m = machine.data
  // Operations may read machines but not accounts: they see the owner's id.
  const role = useOperator()?.role
  const canOpenOwner = role !== undefined && role !== "operations"
  const owner = useApiQuery<Account>(["account", m?.account_id], m && canOpenOwner ? `/v1/admin/accounts/${encodeURIComponent(m.account_id)}` : null)
  const when = (iso?: string | null) => (iso ? <Time iso={iso} /> : "—")
  const link = (href: string, value: string) => (canOpenOwner ? <RecordLink mono href={href}>{value}</RecordLink> : <span className="font-mono text-xs">{value}</span>)
  return (
    <Page parent={{ href: "/machines", title: "Machines" }} title={m?.alias ?? id}>
      {machine.isError ? (
        <ErrorBlock what="this machine" error={machine.error} retry={() => machine.refetch()} />
      ) : !m ? (
        <Skeleton className="h-60 w-full" />
      ) : (
        <>
          <ObjectTitle
            detail={
              <>
                <StatusBadge state={m.deleted_at ? "removed" : m.stale ? "stale" : m.state} />
                <span>{`${formatPlatform(m.platform)} · ${m.architecture}`}</span>
                <span>{m.last_seen_at ? <>Seen <Time iso={m.last_seen_at} relative /></> : "Never seen"}</span>
                <AuditLink id={m.id} />
              </>
            }
          >
            {m.alias}
          </ObjectTitle>
          <Facts
            rows={[
              ["Machine id", <CopyText key="i" className="font-mono text-code" value={m.id} />],
              ["Owner", owner.data ? <RecordLink key="a" href={userHref(m.account_id)}>{owner.data.primary_email}</RecordLink> : link(userHref(m.account_id), m.account_id)],
              ["Team", m.team_id ? link(teamHref(m.team_id), m.team_id) : "—"],
              ["Ready", m.ready ? "Yes" : "No"],
              ["Connector", words(m.connector_state)],
              ["Host service", m.host_service_version ?? "—"],
              ["Update health", words(m.update_health)],
              ["Capabilities", m.observed_capabilities.map((c) => c.replaceAll("_", " ")).join(", ") || "None"],
              ["Installs", m.installation_generation],
              ["Enrolled", when(m.enrolled_at)],
              ["Created", when(m.created_at)],
              ["Revoked", when(m.revoked_at)],
              ["Removed", when(m.deleted_at)],
            ]}
          />
        </>
      )}
    </Page>
  )
}
