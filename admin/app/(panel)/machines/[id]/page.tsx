"use client"

import { useParams } from "next/navigation"
import { AuditList } from "@/components/audit-list"
import { HoverTip } from "@/components/hover-tip"
import { StatusDot, WithDot } from "@/components/status-dot"
import { LastSeen, machineState, systemOf, updateProblem } from "@/components/customers/machines"
import { TunnelsList } from "@/components/customers/tunnels"
import { Details } from "@/components/details"
import { ErrorBlock } from "@/components/error-block"
import { Owner } from "@/components/links"
import { Copied, Facts, FactSkeleton, NeedsAttention, Page, RecordHeader, Tabbed } from "@/components/page"
import { ActionMenu, copyAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { useApiQuery, useCan, type Schemas } from "@/lib/api"
import { sentence } from "@/lib/customers"
import { useCount } from "@/lib/last-count"
import { useTab } from "@/lib/url-state"

const titles = { overview: "Overview", tunnels: "Tunnels", history: "History" }

const words = (value: string) => sentence(value.replaceAll("_", " ")) || "Unknown"

export default function MachinePage() {
  const { id } = useParams<{ id: string }>()
  const admin = useCan("admin")
  const operate = useCan("operate")
  const machine = useApiQuery<Schemas["OperatorMachineRecord"]>(
    ["machine", id],
    `/v1/admin/machines/${encodeURIComponent(id)}`,
    30_000,
  )
  const m = machine.data
  const ofTeam = useCount("team", m && Number(Boolean(m.team_id))) > 0
  const value = (of: (machine: Schemas["OperatorMachineRecord"]) => React.ReactNode) => (m ? of(m) : <FactSkeleton />)
  const tabs = [
    "overview" as const,
    ...(operate ? (["tunnels"] as const) : []),
    ...(admin ? (["history"] as const) : []),
  ]
  const [tab, setTab] = useTab(tabs)
  return (
    <Page parent={{ href: "/machines", title: "Machines" }} title={m?.alias}>
      {machine.isError && !m ? (
        <ErrorBlock what="this machine" error={machine.error} retry={() => machine.refetch()} />
      ) : (
        <>
          <RecordHeader
            titleLine="text-base"
            title={
              m && (
                <WithDot dot={<HoverTip label={machineState(m).label} content={<StatusDot online={m.ready} />} />}>
                  {m.alias}
                </WithDot>
              )
            }
            facts={
              m
                ? [
                    <Owner key="o" person={m.owner} team={{ id: m.team_id, name: m.team_name }} withEmail />,
                    !m.ready && (
                      <>
                        Last seen <LastSeen key="s" machine={m} />
                      </>
                    ),
                  ]
                : []
            }
          >
            <ActionMenu label="More" actions={[copyAction("machine ID", id)]} />
          </RecordHeader>
          <NeedsAttention
            ready={m !== undefined}
            items={
              m
                ? [
                    m.removed_at !== undefined && {
                      key: "removed",
                      title: "Removed",
                      detail: <Time iso={m.removed_at} relative />,
                    },
                    m.too_old && {
                      key: "old",
                      title: `Its version ${m.version} is too old`,
                      detail: "pb asks its owner to update.",
                    },
                    updateProblem(m) !== "" && {
                      key: "update",
                      title: updateProblem(m),
                      detail: words(m.update_error ?? ""),
                    },
                  ]
                : []
            }
          />
          <Tabbed label="Machine" value={tab} onChange={setTab} tabs={tabs.map((t) => ({ id: t, title: titles[t] }))}>
            {tab === "overview" && (
              <>
                <Facts
                  rows={[
                    ofTeam && ["Added by", value((m) => <Owner person={m.owner} withEmail />)],
                    ["System", value(systemOf)],
                    ["Version", value((m) => m.version || "Unknown")],
                    ["Added", value((m) => <Time iso={m.enrolled_at ?? m.created_at} day />)],
                  ]}
                />
                <Details
                  rows={
                    m
                      ? [
                          ["Machine ID", <Copied key="id" value={m.id} />],
                          ["Service version", m.host_service_version],
                          ["Connection", words(m.connector_state)],
                          ["Update state", words(m.update_health)],
                          [
                            "Installed",
                            `${m.installation_generation} ${m.installation_generation === 1 ? "time" : "times"}`,
                          ],
                          ["Can do", sentence(m.observed_capabilities.join(", ").replaceAll("_", " "))],
                        ]
                      : []
                  }
                />
              </>
            )}
            {tab === "tunnels" && <TunnelsList filters={{ machine: id }} onMachine />}
            {tab === "history" && <AuditList filters={{ about: id }} />}
          </Tabbed>
        </>
      )}
    </Page>
  )
}
