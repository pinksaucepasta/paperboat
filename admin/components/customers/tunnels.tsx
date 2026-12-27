"use client"

import { ArrowSquareOutIcon, PauseIcon, PlayIcon, ProhibitIcon } from "@phosphor-icons/react"
import { ActionDialog } from "@/components/action-dialog"
import { BlockAddressDialog } from "@/components/abuse/block-dialogs"
import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { machineHref, RecordLink } from "@/components/links"
import { copyAction, type RowAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { operatorAction, useCan, type Data, type Schemas } from "@/lib/api"
import { useCursorList } from "@/lib/paging"

type Tunnel = Schemas["OperatorTunnel"]
const access: Record<Tunnel["access"], string> = { public: "Anyone", private: "Only them", team: "The team" }

/** The tunnels of one customer or machine, newest first. */
export function TunnelsList({
  filters,
  onMachine,
}: {
  filters: { account: string } | { team: string } | { machine: string }
  onMachine?: boolean
}) {
  const operate = useCan("operate")
  const list = useCursorList<Data<"/v1/admin/tunnels">>("/v1/admin/tunnels", filters, { refetchMs: 30_000 })
  return (
    <CursorTable
      what="tunnels"
      list={list}
      rows={(d) => d.tunnels}
      rowKey={(t) => t.id}
      empty="No tunnels."
      actions={(t) => [
        ...(operate ? actionsFor(t) : []),
        copyAction("address", t.address),
        copyAction("tunnel ID", t.id),
      ]}
      columns={[
        {
          header: "Tunnel",
          cell: (t) => (
            <Name
              title={t.name || t.address}
              state={
                t.blocked
                  ? { label: "Blocked", bad: true }
                  : t.state === "paused"
                    ? { label: t.paused_by_plan ? "Paused: over the Free plan’s limit" : "Paused" }
                    : { label: "Running", ok: true }
              }
            />
          ),
        },
        { header: "Address", className: "hidden w-1/4 xl:table-cell xl:w-[24%]", cell: (t) => t.address },
        ...(onMachine
          ? []
          : [
              {
                header: "Machine",
                className: "hidden w-1/5 md:table-cell xl:w-[17%]",
                cell: (t: Tunnel) =>
                  t.machine_name ? (
                    <RecordLink href={machineHref(t.machine_id)}>{t.machine_name}</RecordLink>
                  ) : (
                    "Removed"
                  ),
              },
            ]),
        { header: "Who can open it", className: "hidden w-36 lg:table-cell xl:w-[15%]", cell: (t) => access[t.access] },
        {
          header: "Created",
          className: "hidden w-36 sm:table-cell xl:w-[14%]",
          cell: (t) => <Time iso={t.created_at} relative />,
        },
      ]}
    />
  )
}

function actionsFor(t: Tunnel): RowAction[] {
  const path = `/v1/admin/tunnels/${encodeURIComponent(t.id)}`
  const name = t.name || t.address
  return [
    ...(t.access === "public" && !t.blocked
      ? [
          {
            key: "open",
            label: "Open",
            icon: ArrowSquareOutIcon,
            onSelect: () => void window.open(`https://${t.address}`, "_blank", "noopener,noreferrer"),
          },
        ]
      : []),
    t.state === "paused"
      ? {
          key: "resume",
          label: "Resume",
          icon: PlayIcon,
          dialog: (c) => (
            <ActionDialog
              {...c}
              title={`Resume ${name}?`}
              description="It serves visitors again."
              target={t.id}
              submitLabel="Resume"
              pendingLabel="Resuming…"
              run={(h) => operatorAction("POST", `${path}/enable`, h, { revision: t.generation })}
            />
          ),
        }
      : {
          key: "pause",
          label: "Pause",
          icon: PauseIcon,
          destructive: true,
          dialog: (c) => (
            <ActionDialog
              {...c}
              title={`Pause ${name}?`}
              description="Visitors can’t open it until it is resumed. They see the pause and can resume it themselves; block the address to stop that."
              target={t.id}
              destructive
              reason
              submitLabel="Pause"
              pendingLabel="Pausing…"
              run={(h) => operatorAction("POST", `${path}/disable`, h, { revision: t.generation })}
            />
          ),
        },
    ...(t.blocked
      ? []
      : [
          {
            key: "block",
            label: "Block address",
            icon: ProhibitIcon,
            destructive: true,
            dialog: (c) => <BlockAddressDialog {...c} address={t.address} />,
          } satisfies RowAction,
        ]),
  ]
}
