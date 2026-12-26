"use client"

import { PlusIcon, PauseIcon, PlayIcon, TrashIcon } from "@phosphor-icons/react"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { Panel } from "@/components/page"
import { AddMainServerDialog } from "@/components/regions/add-server"
import type { RowAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { operatorAction, useCan, type Schemas } from "@/lib/api"
import { useAllPages } from "@/lib/paging"

type ServerNode = Schemas["ServerNode"]
type Row = {
  key: string
  name: string
  below?: string
  version?: string
  state: string
  ok: boolean
  seen?: string
  server?: ServerNode
}

const states: Record<ServerNode["state"], string> = {
  registered: "Being added",
  active: "Running",
  draining: "Being emptied",
  removed: "Removed",
}

/** What every region depends on: our own servers. */
export function MainServers() {
  const admin = useCan("admin")
  const [adding, setAdding] = useState(false)
  const servers = useAllPages<ServerNode>("/v1/admin/server-nodes", "nodes", (all) =>
    all?.some((n) => n.state !== "active") ? 5000 : 15_000,
  )
  const rows: Row[] | undefined = servers.data && [
    ...servers.data.map((n) => ({
      key: n.id,
      name: "Server",
      below: n.public_address,
      version: n.version,
      state: n.state === "active" && !n.healthy ? "Not answering" : states[n.state],
      ok: n.state !== "active" || n.healthy,
      seen: n.last_seen_at,
      server: n,
    })),
  ]
  return (
    <Panel
      title="API servers"
      action={
        admin && (
          <Button size="lg" onClick={() => setAdding(true)}>
            <PlusIcon data-icon="inline-start" />
            Add API server
          </Button>
        )
      }
    >
      {servers.isError && !servers.data ? (
        <ErrorBlock what="the API servers" error={servers.error} retry={() => servers.refetch()} />
      ) : (
        <Table
          items={rows}
          placeholders={3}
          rowKey={(r) => r.key}
          empty="No API servers yet."
          columns={[
            {
              header: "Name",
              cell: (r) => (
                <Name
                  title={r.name}
                  state={{
                    label: r.state,
                    ok: r.state === "Running",
                    warn: r.state === "Being added" || r.state === "Being emptied",
                    bad: !r.ok,
                  }}
                  mark={
                    r.state !== "Running" && (
                      <span
                        className={
                          r.ok
                            ? "shrink-0 text-xs text-muted-foreground trim-cap"
                            : "shrink-0 text-xs text-destructive trim-cap"
                        }
                      >
                        {r.state}
                      </span>
                    )
                  }
                />
              ),
            },
            { header: "Address", className: "hidden w-56 lg:table-cell xl:w-[23%]", cell: (r) => r.below },
            { header: "Version", className: "hidden w-44 md:table-cell xl:w-[18%]", cell: (r) => r.version },
            {
              header: "Last report",
              className: "w-36 xl:w-[15%]",
              cell: (r) => (r.seen ? <Time iso={r.seen} relative /> : "Never"),
            },
          ]}
          actions={(r) => (admin && r.server ? actionsFor(r.server) : [])}
        />
      )}
      {adding && <AddMainServerDialog open onOpenChange={setAdding} />}
    </Panel>
  )
}

function actionsFor(n: ServerNode): RowAction[] {
  const path = (action: string) => `/v1/admin/server-nodes/${encodeURIComponent(n.id)}/${action}`
  const name = n.public_address || "the server"
  return [
    ...(n.state === "draining"
      ? [
          {
            key: "resume",
            label: "Put back in service",
            icon: PlayIcon,
            dialog: (c) => (
              <ActionDialog
                {...c}
                title={`Put ${name} back in service?`}
                description="Works only in the first seconds. After that, remove it and add a new one."
                target={n.id}
                submitLabel="Put back"
                pendingLabel="Putting back…"
                run={(h) => operatorAction("POST", path("resume"), h, {})}
              />
            ),
          } satisfies RowAction,
        ]
      : []),
    ...(n.state === "active"
      ? [
          {
            key: "drain",
            label: "Take out of service",
            icon: PauseIcon,
            destructive: true,
            dialog: (c) => (
              <ActionDialog
                {...c}
                title={`Take ${name} out of service?`}
                description="No new requests reach it, and it stops when the open ones are done. It can be put back only in the first seconds."
                target={n.id}
                destructive
                reason
                submitLabel="Take out"
                pendingLabel="Taking out…"
                run={(h) => operatorAction("POST", path("drain"), h, {})}
              />
            ),
          } satisfies RowAction,
        ]
      : []),
    {
      key: "remove",
      label: "Remove server",
      icon: TrashIcon,
      destructive: true,
      dialog: (c) => (
        <ActionDialog
          {...c}
          title={`Remove ${name}?`}
          description="It can’t come back; add a new one instead."
          target={n.id}
          destructive
          reason
          confirmName={name}
          submitLabel="Remove"
          pendingLabel="Removing…"
          run={(h) => operatorAction("POST", path("remove"), h, {})}
        />
      ),
    },
  ]
}
