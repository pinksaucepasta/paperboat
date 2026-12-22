"use client"

import { Panel } from "@/components/page"
import { RecordLink, teamHref } from "@/components/links"
import { BanState } from "@/components/ban-state"
import { useApiQuery, type Data } from "@/lib/api"

/** The teams a user owns: the server's team search also matches the owner id. */
export function OwnedTeams({ account }: { account: string }) {
  const found = useApiQuery<Data<"/v1/admin/teams">>(["owned-teams", account], `/v1/admin/teams?q=${encodeURIComponent(account)}&limit=20`)
  const teams = (found.data?.teams ?? []).filter((t) => t.owner_account === account)
  if (teams.length === 0) return null
  return (
    <Panel title="Teams they own">
      <ul className="border-t border-divider text-sm" data-owned-teams>
        {teams.map((t) => (
          <li key={t.id} className="flex min-h-11 items-center gap-4 border-b border-divider">
            <RecordLink mono href={teamHref(t.id)}>{t.id}</RecordLink>
            <BanState banned={t.suspended} state="active" reason={t.ban_reason} />
          </li>
        ))}
      </ul>
    </Panel>
  )
}
