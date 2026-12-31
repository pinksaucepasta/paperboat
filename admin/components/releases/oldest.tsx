"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { TextField } from "@/components/fields"
import { Panel } from "@/components/page"
import type { DialogControl } from "@/components/row-menu"
import { Time } from "@/components/time"
import { operatorAction, useApiQuery, useCan, type Schemas } from "@/lib/api"
import { isVersion } from "@/lib/releases"

type Policy = Schemas["AdminClientUpdatePolicy"]
type Part = { id: string; name: string; below: string; effect: string }

const parts: Part[] = [
  {
    id: "pb",
    name: "pb",
    below: "On the machines of users",
    effect: "Older ones are told to update the next time they are used.",
  },
  {
    id: "edge",
    name: "Edge",
    below: "Nodes for tunnels",
    effect: "Older nodes are refused within a minute and told how to update.",
  },
  {
    id: "relay",
    name: "Relay",
    below: "Nodes for connections that can’t be direct",
    effect: "Older nodes are refused within a minute and told how to update.",
  },
  { id: "pbh", name: "pbh", below: "Installs and updates those nodes", effect: "Older ones are told to update." },
]
const pathOf = (part: Part) => `/v1/admin/client-update-policy${part.id === "pb" ? "" : `?component=${part.id}`}`

function ChangeDialog({ part, policy, ...control }: { part: Part; policy: Policy } & DialogControl) {
  const [version, setVersion] = useState(policy.minimum_version)
  const [from, setFrom] = useState("")
  const none = version === ""
  const at = from ? Date.parse(from) : undefined
  return (
    <ActionDialog
      {...control}
      title={`Oldest allowed ${part.name}`}
      description={`${part.below}. ${none ? "Every version is allowed again." : `${part.effect} They see the reason.`}`}
      target="client-update-policy"
      destructive={!none}
      reason
      submitLabel={none ? "Allow every version" : "Save"}
      pendingLabel={none ? "Allowing…" : "Saving…"}
      valid={(none || isVersion(version)) && !Number.isNaN(at)}
      run={(h) =>
        operatorAction("PUT", pathOf(part), h, {
          expected_revision: policy.revision,
          minimum_version: version,
          reason: none ? "" : h.reason,
          enforce_at: !none && at ? new Date(at).toISOString() : null,
        })
      }
    >
      <TextField
        label="Version"
        value={version}
        onChange={(v) => setVersion(v.trim())}
        placeholder={policy.latest_version ?? "2026.12.23.1"}
        hint={
          policy.latest_version
            ? `The newest is ${policy.latest_version}. Empty allows every version.`
            : "Empty allows every version."
        }
      />
      {!none && (
        <TextField
          label="From"
          optional
          type="datetime-local"
          value={from}
          onChange={setFrom}
          hint="Empty starts now."
        />
      )}
    </ActionDialog>
  )
}

/** The oldest version of each part that still works with us. */
export function OldestAllowed() {
  const admin = useCan("admin")
  const pb = useApiQuery<Policy>(["oldest", "pb"], pathOf(parts[0]))
  const edge = useApiQuery<Policy>(["oldest", "edge"], pathOf(parts[1]))
  const relay = useApiQuery<Policy>(["oldest", "relay"], pathOf(parts[2]))
  const pbh = useApiQuery<Policy>(["oldest", "pbh"], pathOf(parts[3]))
  const all = [pb, edge, relay, pbh]
  const failed = all.find((q) => q.isError && !q.data)
  const rows = all.every((q) => q.data) ? parts.map((part, index) => ({ part, policy: all[index].data! })) : undefined
  return (
    <Panel title="Oldest allowed version">
      {failed ? (
        <ErrorBlock
          what="the oldest allowed versions"
          error={failed.error!}
          retry={() => all.forEach((q) => void q.refetch())}
        />
      ) : (
        <Table
          items={rows}
          placeholders={4}
          rowKey={(r) => r.part.id}
          empty=""
          actions={
            admin
              ? (r) => [
                  {
                    key: "change",
                    label: "Change",
                    dialog: (c) => <ChangeDialog {...c} part={r.part} policy={r.policy} />,
                  },
                ]
              : undefined
          }
          columns={[
            { header: "Part", cell: (r) => <Name title={r.part.name} /> },
            {
              header: "Oldest allowed",
              className: "w-40 xl:w-[16%]",
              cell: (r) => (
                <span className={r.policy.minimum_version ? "text-foreground tabular-nums" : undefined}>
                  {r.policy.minimum_version || "Any"}
                </span>
              ),
            },
            {
              header: "Newest",
              className: "hidden w-40 sm:table-cell xl:w-[16%]",
              cell: (r) => r.policy.latest_version || "None yet",
            },
            { header: "Reason", className: "hidden w-1/4 lg:table-cell", cell: (r) => r.policy.reason },
            {
              header: "Since",
              className: "hidden w-36 md:table-cell xl:w-[15%]",
              cell: (r) =>
                r.policy.enforce_at && r.policy.minimum_version ? <Time iso={r.policy.enforce_at} relative /> : "",
            },
          ]}
        />
      )}
    </Panel>
  )
}
