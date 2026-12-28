"use client"

import { useParams } from "next/navigation"
import { AuditList } from "@/components/audit-list"
import { HoverTip } from "@/components/hover-tip"
import { StatusDot } from "@/components/status-dot"
import { LastSeen, machineState, systemOf, updateProblem } from "@/components/customers/machines"
import { TunnelsList } from "@/components/customers/tunnels"
import { Details } from "@/components/details"
import { ErrorBlock } from "@/components/error-block"
import { Owner } from "@/components/links"
import { Copied, Facts, NeedsAttention, Page, RecordHeader, Tabbed } from "@/components/page"
import { ActionMenu, copyAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { Skeleton } from "@/components/ui/skeleton"
import { useApiQuery, useCan, type Schemas } from "@/lib/api"
import { sentence } from "@/lib/customers"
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
            title={
              m && (
                <span className="flex items-center gap-2">
                  {m.alias}
                  <HoverTip label={machineState(m).label} content={<StatusDot online={m.ready} letters="small" />} />
                </span>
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
            {m && <ActionMenu label="More" actions={[copyAction("machine ID", id)]} />}
          </RecordHeader>
          {m && (
            <NeedsAttention
              items={[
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
              ]}
            />
          )}
          <Tabbed label="Machine" value={tab} onChange={setTab} tabs={tabs.map((t) => ({ id: t, title: titles[t] }))}>
            {tab === "overview" &&
              (m ? (
                <>
                  <Facts
                    rows={[
                      Boolean(m.team_id) && ["Added by", <Owner key="p" person={m.owner} withEmail />],
                      ["System", systemOf(m)],
                      ["Version", m.version || "Unknown"],
                      ["Added", <Time key="a" iso={m.enrolled_at ?? m.created_at} day />],
                    ]}
                  />
                  <Details
                    rows={[
                      ["Machine ID", <Copied key="id" value={m.id} />],
                      ["Service version", m.host_service_version],
                      ["Connection", words(m.connector_state)],
                      ["Update state", words(m.update_health)],
                      [
                        "Installed",
                        `${m.installation_generation} ${m.installation_generation === 1 ? "time" : "times"}`,
                      ],
                      ["Can do", sentence(m.observed_capabilities.join(", ").replaceAll("_", " "))],
                    ]}
                  />
                </>
              ) : (
                <Skeleton className="h-40 w-full" />
              ))}
            {tab === "tunnels" && <TunnelsList filters={{ machine: id }} onMachine />}
            {tab === "history" && <AuditList filters={{ about: id }} />}
          </Tabbed>
        </>
      )}
    </Page>
  )
}
