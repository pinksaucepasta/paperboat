"use client"

import { useParams } from "next/navigation"
import { useState } from "react"
import { AuditList } from "@/components/audit-list"
import { CustomerAttention } from "@/components/customers/attention"
import { BanDialog, UnbanDialog } from "@/components/customers/ban"
import { GiveDialog } from "@/components/customers/give-dialog"
import { MachinesList } from "@/components/customers/machines"
import { MembersList } from "@/components/customers/members"
import { Allowances, Plan, Usage } from "@/components/customers/overview"
import { OwnServers } from "@/components/customers/own-servers"
import { TunnelsList } from "@/components/customers/tunnels"
import { ErrorBlock } from "@/components/error-block"
import { Owner, teamName } from "@/components/links"
import { Page, RecordHeader, Tabbed } from "@/components/page"
import { ActionMenu, copyAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { DangerRow, DangerZone } from "@/components/section"
import { Button } from "@/components/button"
import { useApiQuery, useCan, useFeature, type Data, type Schemas } from "@/lib/api"
import { planName } from "@/lib/customers"
import { useTab } from "@/lib/url-state"

type Team = Schemas["OperatorTeamRecord"]

const tabs = ["overview", "members", "machines", "tunnels", "servers", "history"] as const
const adminTabs: (typeof tabs)[number][] = ["tunnels", "servers", "history"]
const titles = {
  overview: "Overview",
  members: "Members",
  machines: "Machines",
  tunnels: "Tunnels",
  servers: "Own regions",
  history: "History",
}

export default function TeamPage() {
  const { id } = useParams<{ id: string }>()
  const admin = useCan("admin")
  const billing = useCan("billing")
  const sells = useFeature("billing")
  const team = useApiQuery<Team>(["team", id], `/v1/admin/teams/${encodeURIComponent(id)}`)
  const t = team.data
  const entitlements = useApiQuery<Data<"/v1/admin/billing/workspaces/{workspace_id}/entitlements">>(
    ["entitlements", id],
    sells && admin && t && !t.deleted_at
      ? `/v1/admin/billing/workspaces/${encodeURIComponent(`team:${id}`)}/entitlements`
      : null,
  )
  const allowed = entitlements.data ?? (entitlements.isLoading || !t ? undefined : null)
  const shown = tabs.filter((tab) => admin || !adminTabs.includes(tab))
  const [tab, setTab] = useTab(shown)
  const [dialog, setDialog] = useState<"ban" | "unban" | "give">()
  const title = t && teamName(t)
  const control = { open: true, onOpenChange: () => setDialog(undefined) }
  const customer = t && ({ kind: "teams", id, name: teamName(t), revision: t.generation } as const)
  return (
    <Page parent={{ href: "/teams", title: "Teams" }} title={title}>
      {team.isError && !t ? (
        <ErrorBlock what="this team" error={team.error} retry={() => team.refetch()} />
      ) : (
        <>
          <RecordHeader
            title={title}
            facts={
              t
                ? [
                    <>
                      Owned by <Owner key="o" person={t.owner} withEmail />
                    </>,
                    sells && planName(t.plan),
                    <>
                      Created <Time key="c" iso={t.created_at} relative />
                    </>,
                    t.deleted_at && "Deleted",
                  ]
                : []
            }
          >
            {sells && admin && billing && !t?.suspended && !t?.deleted_at && (
              <Button size="lg" disabled={!t} onClick={() => setDialog("give")}>
                Give plan or allowance
              </Button>
            )}
            <ActionMenu label="More" actions={[copyAction("team ID", id)]} />
          </RecordHeader>
          <CustomerAttention
            scope="team"
            id={id}
            customer={t}
            banned={Boolean(t?.banned_at)}
            entitlements={allowed}
            unban={() => setDialog("unban")}
            give={() => setDialog("give")}
          />
          <Tabbed
            label="Team"
            value={tab}
            onChange={setTab}
            tabs={shown.map((name) => ({
              id: name,
              title: titles[name],
              ...((name === "members" || name === "machines") && { count: t?.[name] }),
            }))}
          >
            {tab === "overview" && (
              <>
                {sells && (
                  <>
                    {admin && !t?.deleted_at && <Usage query={entitlements} />}
                    <Plan record={t} team />
                    <Allowances
                      entitlements={allowed}
                      plan={t && (t.billing ? { billing: t.billing, name: teamName(t) } : null)}
                    />
                  </>
                )}
                {admin && !t?.deleted_at && !t?.banned_at && (
                  <DangerZone>
                    <DangerRow
                      title="Ban"
                      description="Its members lose access and its tunnels stop. Its data is kept."
                      action="Ban"
                      disabled={!t}
                      onAction={() => setDialog("ban")}
                    />
                  </DangerZone>
                )}
              </>
            )}
            {tab === "members" && <MembersList team={id} />}
            {tab === "machines" && <MachinesList filters={{ team: id }} />}
            {tab === "tunnels" && <TunnelsList filters={{ team: id }} />}
            {tab === "servers" && <OwnServers scope="team" id={id} />}
            {tab === "history" && <AuditList filters={{ about: id }} />}
          </Tabbed>
        </>
      )}
      {t && customer && dialog === "ban" && <BanDialog {...control} customer={customer} />}
      {t && customer && dialog === "unban" && <UnbanDialog {...control} customer={customer} />}
      {t && dialog === "give" && (
        <GiveDialog
          scope="team"
          id={id}
          name={teamName(t)}
          revision={t.billing?.revision ?? 1}
          entitlements={entitlements.data}
          close={() => setDialog(undefined)}
        />
      )}
    </Page>
  )
}
