"use client"

import { useMemo, useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { CommandBlock } from "@/components/command-block"
import { Panel } from "@/components/page"
import { RowMenu, type RowAction } from "@/components/row-menu"
import { Mono, StatusBadge } from "@/components/values"
import { TextField } from "@/components/fields"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"
import { DataTable } from "@/components/data-table"
import { ListToolbar } from "@/components/list-toolbar"
import { useCursorList } from "@/lib/paging"
import { operatorAction, useOperator, type Data } from "@/lib/api"

type Nodes = Data<"/v1/admin/server-nodes">
type ServerNode = Nodes["nodes"][number]

/** The command the new server host runs: it prints a claim code (15 minutes) and waits to be enrolled. */
export function enrollNodeCommand(region: string, instance: string, host: string): string {
  return `paperboat-server enroll-node -region ${region} -instance ${instance} -host ${host} -config-out /etc/paperboat/node.json`
}

function Enrol() {
  const [region, setRegion] = useState("")
  const [instance, setInstance] = useState("slot-01")
  const [host, setHost] = useState("")
  const [address, setAddress] = useState("")
  const [code, setCode] = useState("")
  const ready = /^[a-z][a-z0-9-]{0,62}$/.test(region) && /^slot-\d{2}$/.test(instance) && host.length > 0
  const command = ready ? enrollNodeCommand(region, instance, host) : ""
  return (
    <Panel title="Enrol a server node">
      <div className="surface flex flex-col gap-4 p-4" data-enrol-server-node>
        <div className="grid gap-3 md:grid-cols-3">
          <TextField label="Region" value={region} onChange={setRegion} placeholder="hel" />
          <TextField label="Instance" value={instance} onChange={setInstance} placeholder="slot-01" />
          <TextField label="Hostname" value={host} onChange={(v) => setHost(v.trim())} placeholder="server-3.example.test" />
        </div>
        <div className="flex flex-col gap-1.5">
          <span className="text-sm font-medium">Run on the host</span>
          {command ? <div data-install-command><CommandBlock command={command} /></div> : <p className="rounded-lg bg-muted px-3.5 py-3 text-xs text-muted-foreground">Fill in region, instance and hostname.</p>}
          <span className="text-xs text-muted-foreground">It prints a claim code (15 minutes) and waits on port 7277. Afterwards start it with:</span>
          <CommandBlock command="paperboat-server serve --config /etc/paperboat/node.json" />
        </div>
        <ActionDialog
          title="Enrol the server node"
          description="An enrolled node claims it on port 7277 and sends its configuration."
          target={address || "-"}
          submitLabel="Enrol server node"
          valid={address.length > 0 && address.length <= 300 && code.length > 0 && code.length <= 200}
          trigger={(open) => <div><Button size="lg" disabled={!ready} onClick={() => { if (!address) setAddress(`${host}:7277`); open() }}>I ran it, enrol the node</Button></div>}
          run={(h) => operatorAction("POST", "/v1/admin/server-nodes/enrollments", h, { address, code })}
          onDone={() => { setCode(""); setAddress("") }}
        >
          <TextField label="Claim address" value={address} onChange={(v) => setAddress(v.trim())} placeholder={host ? `${host}:7277` : "host:7277"} />
          <TextField label="Claim code" value={code} onChange={(v) => setCode(v.trim())} type="password" autoComplete="off" hint="pbs1.… Used once." />
        </ActionDialog>
      </div>
    </Panel>
  )
}

function Actions({ n }: { n: ServerNode }) {
  const path = (a: string) => `/v1/admin/server-nodes/${encodeURIComponent(n.id)}/${a}`
  const actions: RowAction[] = [
    n.state === "draining"
      ? {
          key: "resume",
          label: "Resume",
          dialog: (c) => (
            <ActionDialog
              {...c}
              title={`Resume ${n.id}`}
              description="Cancels the drain. Works only in the first seconds; after that, remove it and enrol a new node."
              target={n.id}
              submitLabel="Resume node"
              run={(h) => operatorAction("POST", path("resume"), h, {})}
            />
          ),
        }
      : {
          key: "drain",
          label: "Drain",
          destructive: true,
          dialog: (c) => (
            <ActionDialog
              {...c}
              title={`Drain ${n.id}`}
              description="Takes it out of the region map and DNS, then shuts it down once connections finish."
              target={n.id}
              destructive
              confirmWord={n.id}
              submitLabel="Drain node"
              run={(h) => operatorAction("POST", path("drain"), h, {})}
            />
          ),
        },
    {
      key: "remove",
      label: "Remove",
      destructive: true,
      dialog: (c) => (
        <ActionDialog
          {...c}
          title={`Remove ${n.id}`}
          description="Its heartbeats are refused and it can’t rejoin. Enrol a new node to replace it."
          target={n.id}
          destructive
          confirmWord={n.id}
          submitLabel="Remove node"
          run={(h) => operatorAction("POST", path("remove"), h, {})}
        />
      ),
    },
  ]
  return <RowMenu label={n.id} actions={actions} data-server-node-actions={n.id} />
}

export function ServerNodesTab() {
  const admin = useOperator()?.role === "admin"
  const filters = useMemo(() => ({}), [])
  const [enrolling, setEnrolling] = useState(false)
  // Fast while a node is joining or draining, slower otherwise.
  const list = useCursorList<Nodes>("/v1/admin/server-nodes", filters, "after", (d) => (enrolling || d?.nodes.some((n) => n.state !== "active") ? 5000 : 15_000))
  return (
    <div className="flex flex-col gap-3">
      {admin && (
        <ListToolbar>
          <Button size="lg" variant={enrolling ? "outline" : "default"} aria-expanded={enrolling} onClick={() => setEnrolling(!enrolling)}>
            {enrolling ? "Close" : "Enrol a server node"}
          </Button>
        </ListToolbar>
      )}
      {enrolling && <Enrol />}
      <DataTable
        what="server nodes"
        list={list}
        rows={(d) => d.nodes}
        rowKey={(n) => n.id}
        rowProps={(n) => ({ "data-server-node": n.id })}
        empty="No server nodes yet."
        columns={[
          { header: "Node", cell: (n) => <span className="flex flex-col"><span className="font-medium">{n.id}</span><span className="text-xs text-muted-foreground">{n.public_address}</span></span> },
          { header: "Region", className: "hidden sm:table-cell", cell: (n) => n.region },
          { header: "State", cell: (n) => <StatusBadge state={n.state === "active" ? (n.healthy ? "ready" : "unhealthy") : n.state} /> },
          { header: "Version", className: "hidden md:table-cell", cell: (n) => <Mono>{n.version}</Mono> },
          { header: "Seen", className: "hidden md:table-cell", cell: (n) => (n.last_seen_at ? <Time iso={n.last_seen_at} relative /> : "Waiting") },
          { header: "", className: "w-12", cell: (n) => (admin ? <Actions n={n} /> : null) },
        ]}
      />
    </div>
  )
}
