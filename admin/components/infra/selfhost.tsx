"use client"

import { useMemo, useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { CommandBlock } from "@/components/command-block"
import { Panel } from "@/components/page"
import { RowMenu, type DialogControl, type RowAction } from "@/components/row-menu"
import { ErrorBlock } from "@/components/error-block"
import { StatusBadge } from "@/components/filters"
import { SelectField, TextField } from "@/components/fields"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { PagerBar } from "@/components/data-table"
import { useCursorList } from "@/lib/paging"
import { operatorAction, useApiQuery, useOperator, type ActionHeaders, type Data, type Schemas } from "@/lib/api"
import { useNow } from "@/lib/use-now"

type Inventory = Data<"/v1/admin/selfhost/installations">
type Installation = Inventory["installations"][number]
type InstallOptions = Data<"/v1/admin/selfhost/install-options">

const kinds: [string, string][] = [["relay", "Relay"], ["tunnel", "Edge (previews and tunnels)"], ["both", "Relay and edge"]]
// A node name is <region>-<label>.<domain>: a DNS label, so no "_".
const slug = /^[a-z][a-z0-9-]{0,62}$/
const labelPattern = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/
const ipv4 = /^(\d{1,3})(\.\d{1,3}){3}$/
const codePattern = /^pbh1\.[A-Za-z0-9_-]{43}\.[A-Za-z0-9_-]{43}$/

type PortCheck = Schemas["SelfhostPortCheck"]

/** The node's DNS name; the server publishes it and refuses an endpoint host that is not exactly this. */
export const nodeName = (region: string, label: string, nodeDomain: string) => `${region}-${label}.${nodeDomain}`

/**
 * The one command the operator runs on the new host: the signed self-host installer, which installs `pbh` and runs
 * `pbh install` with these options. The one-time code is made there, by `pbh`, not by the server.
 * A Paperboat-run edge cannot start without the server's route domains, so an edge (or both) carries `serverFlags`.
 */
export function installCommand(installerUrl: string, kind: string, endpointHost: string, region: string, label: string, serverFlags: string[] = []): string {
  const parts = [`curl -fsSL ${installerUrl} | sh -s --`, `--${kind === "tunnel" ? "edge" : kind}`, `--endpoint-host ${endpointHost}`, `--region ${region}`, `--name ${label}`]
  if (kind !== "relay") parts.push(...serverFlags)
  return parts.join(" ")
}

/** One line per failed port: what to open in the cloud firewall. */
function PortChecks({ checks }: { checks: PortCheck[] }) {
  const rows = new Map<string, Partial<Record<PortCheck["family"], PortCheck>>>()
  for (const c of checks.filter((c) => c.port > 0)) rows.set(`${c.port}/${c.protocol}`, { ...rows.get(`${c.port}/${c.protocol}`), [c.family]: c })
  const cell = (c?: PortCheck) => (c ? <span className={c.reachable ? "text-muted-foreground" : "text-destructive"}>{c.reachable ? "✓ reachable" : `✗ ${c.detail}`}</span> : "—")
  const failed = checks.filter((c) => !c.reachable)
  return (
    <div className="flex flex-col gap-2" data-port-checks>
      <table className="w-full text-left text-xs [&_td]:py-1 [&_th]:py-1 [&_th]:font-medium">
        <thead><tr><th>Port</th><th>IPv4</th><th>IPv6</th></tr></thead>
        <tbody>{[...rows].map(([port, r]) => <tr key={port}><td className="tabular-nums">{port}</td><td>{cell(r.ipv4)}</td><td>{cell(r.ipv6)}</td></tr>)}</tbody>
      </table>
      {checks.filter((c) => c.family === "ipv6" && c.port === 0 && c.reachable).map((c) => <p key="ipv6-none" className="text-xs text-muted-foreground" data-ipv6-none>IPv6: {c.detail}. The node gets an A record only.</p>)}
      {failed.map((c) => (
        <p key={`${c.family}${c.port}${c.protocol}`} className="text-xs text-destructive">
          {c.port > 0 ? `Open ${c.port}/${c.protocol} over ${c.family} in your cloud firewall.` : `${c.family}: ${c.detail}.`}
        </p>
      ))}
    </div>
  )
}

/**
 * Enrol a relay/edge: name it (region + label), run the command on the host, paste its public IPv4 address and the
 * code it prints, check the ports from here, then enrol. The node's DNS name comes from the server, not the operator.
 */
function EnrolFlow() {
  const [kind, setKind] = useState("relay")
  const [region, setRegion] = useState("")
  const [label, setLabel] = useState("")
  const [address, setAddress] = useState("")
  const [code, setCode] = useState("")
  const [checked, setChecked] = useState<{ key: string; checks: PortCheck[] }>()
  const options = useApiQuery<InstallOptions>(["selfhost-install-options"], "/v1/admin/selfhost/install-options")
  const needsFlags = kind !== "relay"
  const flags = options.data?.server_flags
  const nodeDomain = options.data?.node_domain
  const named = slug.test(region) && labelPattern.test(label) && region.length + label.length < 63
  const name = named && nodeDomain ? nodeName(region, label, nodeDomain) : ""
  const command = name && options.data && (flags || !needsFlags) ? installCommand(options.data.installer_url, kind, name, region, label, flags) : ""
  const connected = ipv4.test(address) && codePattern.test(code)
  const key = `${address}|${code}`
  const passed = connected && checked?.key === key && checked.checks.every((c) => c.reachable)
  const claim = (path: string) => (h: ActionHeaders) => operatorAction<{ checks: PortCheck[] }>("POST", path, h, { address, code })
  return (
    <Panel title="Enrol a node">
      <div className="flex flex-col gap-4" data-enrol-node>
        <div className="grid gap-3 md:grid-cols-3">
          <SelectField label="Runs" value={kind} onChange={setKind} options={kinds} />
          <TextField label="Region" value={region} onChange={(v) => setRegion(v.trim())} placeholder="europe" />
          <TextField label="Label" value={label} onChange={(v) => setLabel(v.trim())} placeholder="helsinki-1" hint="City and number." />
        </div>
        <div className="flex flex-col gap-1.5">
          <span className="text-sm font-medium">1. Run on the host</span>
          {options.error ? <ErrorBlock what="install options" error={options.error} retry={() => options.refetch()} /> : null}
          {name ? <span className="text-xs text-muted-foreground">Node name <code data-node-name>{name}</code></span> : null}
          {command ? <CommandBlock command={command} wrap data-install-command /> : !options.error && <p className="rounded-lg bg-muted px-3.5 py-3 text-xs text-muted-foreground">Fill in the region and label.</p>}
          <span className="text-xs text-muted-foreground">Needs root, Docker and systemd. It prints a claim address and code.</span>
        </div>
        <div className="flex flex-col gap-3">
          <span className="text-sm font-medium">2. Check the ports, then enrol</span>
          <div className="grid gap-3 md:grid-cols-2">
            <TextField label="Public IPv4 address" value={address} onChange={(v) => setAddress(v.trim())} placeholder="203.0.113.7" />
            <TextField label="Self-host code" value={code} onChange={(v) => setCode(v.trim())} type="password" autoComplete="off" hint="pbh1.… Used once." />
          </div>
          {checked && checked.key === key ? <PortChecks checks={checked.checks} /> : null}
          <div className="flex gap-2">
            <ActionDialog
              title="Check ports"
              description="The control plane dials every port the node needs, over IPv4 and, when the node has one, IPv6. Nothing is claimed."
              target={address || "-"}
              submitLabel="Check ports"
              valid={connected}
              trigger={(open) => <Button size="lg" variant="outline" disabled={!connected} onClick={open}>Check ports</Button>}
              run={claim("/v1/admin/selfhost/port-checks")}
              onDone={(r) => setChecked({ key, checks: r.checks })}
            />
            <ActionDialog
              title="Enrol the node"
              description="Claims the node with the code it printed. Refused when a required port is unreachable."
              target={address || "-"}
              submitLabel="Enrol node"
              valid={passed}
              trigger={(open) => <Button size="lg" disabled={!passed} onClick={open}>Enrol node</Button>}
              run={claim("/v1/admin/selfhost/enrollments")}
              onDone={() => { setCode(""); setAddress(""); setChecked(undefined) }}
            />
          </div>
        </div>
      </div>
    </Panel>
  )
}

const updateSteps: Record<string, string> = {
  requested: "waiting for check-in",
  downloading: "downloading",
  verifying: "verifying signature",
  swapping: "keeping current version",
  checking: "installing, health check",
  succeeded: "updated",
  rolled_back: "rolled back",
  failed: "update failed",
}

/** The node's release, how its last update went (live while it runs), and whether it is outdated or below the floor. */
function VersionCell({ i }: { i: Installation }) {
  const update = i.update
  const now = useNow()
  const recent = update && now - Date.parse(update.updated_at) < 86_400_000
  const failure = update && (update.state === "failed" || update.state === "rolled_back")
  return (
    <td data-node-version={i.version ?? ""}>
      <div className="tabular-nums">{i.version || "—"}</div>
      {update && recent ? (
        <div className={failure ? "text-xs text-destructive" : "text-xs text-muted-foreground"} title={failure ? `${update.detail ?? ""} ${update.support_reference ?? ""}`.trim() : undefined} data-node-update={update.state}>
          {update.target_version}: {updateSteps[update.state] ?? update.state}
          {failure && update.support_reference ? ` · ${update.support_reference}` : ""}
        </div>
      ) : i.update_required ? (
        <div className="text-xs text-destructive" title={i.update_required}>Update required</div>
      ) : i.update_available ? (
        <div className="text-xs text-muted-foreground">Outdated: {i.update_available} published</div>
      ) : null}
    </td>
  )
}

function Row({ i, admin }: { i: Installation; admin: boolean }) {
  const running = i.update && !["succeeded", "rolled_back", "failed"].includes(i.update.state)
  const target = i.update_available
  return (
    <tr className="[&>td]:h-14 [&>td]:px-3" data-installation={i.installation_id}>
      <td><div className="font-medium">{i.name || i.node_id}</div><div className="text-xs text-muted-foreground">{i.endpoint_host || "Address pending"}</div></td>
      <td className="first-letter:uppercase">{i.capability}</td>
      <td><StatusBadge state={i.enrollment_state === "pending" ? "waiting" : i.ready ? "ready" : "stale"} /></td>
      <td className="first-letter:uppercase">{i.scope_kind}</td>
      <VersionCell i={i} />
      <td>{i.last_heartbeat_at ? <Time iso={i.last_heartbeat_at} relative /> : "Waiting"}</td>
      <td>
        {admin && (
          <RowMenu
            label={i.name || i.node_id}
            data-installation-actions={i.installation_id}
            actions={[
              ...(target && !running
                ? ([
                    {
                      key: "update",
                      label: `Update to ${target}`,
                      dialog: (c: DialogControl) => (
                        <ActionDialog
                          {...c}
                          title={`Update ${i.name || i.node_id} to ${target}`}
                          description="The node checks in within a minute, verifies the signed release, keeps the current version, and rolls back on its own if the new one fails its health check. Progress shows in this row."
                          target={i.installation_id}
                          confirmWord={i.installation_id}
                          submitLabel="Update"
                          run={(h) => operatorAction("POST", `/v1/admin/selfhost/installations/${encodeURIComponent(i.installation_id)}/update`, h)}
                        />
                      ),
                    },
                  ] satisfies RowAction[])
                : []),
              {
                key: "remove",
                label: "Remove",
                destructive: true,
                dialog: (c) => (
                  <ActionDialog
                    {...c}
                    title={`Remove ${i.name || i.node_id}`}
                    description="It stops serving and its credentials are revoked. Uninstall it on the host afterwards."
                    target={i.installation_id}
                    destructive
                    confirmWord={i.installation_id}
                    submitLabel="Remove installation"
                    run={(h) => operatorAction("DELETE", `/v1/admin/selfhost/installations/${encodeURIComponent(i.installation_id)}`, h)}
                  />
                ),
              },
            ]}
          />
        )}
      </td>
    </tr>
  )
}

export function SelfhostTab() {
  const admin = useOperator()?.role === "admin"
  const filters = useMemo(() => ({ sort: "newest" }), [])
  const q = useCursorList<Inventory>("/v1/admin/selfhost/installations", filters, "cursor", 5000)
  return (
    <div className="flex flex-col gap-8">
      {admin && <EnrolFlow />}
      {q.isError ? (
        <ErrorBlock what="installed nodes" error={q.error} retry={() => q.refetch()} />
      ) : !q.data ? (
        <Skeleton className="h-32 w-full" />
      ) : (
        <div data-table="installed nodes" data-state={q.data.installations.length === 0 ? "empty" : "ready"}>
          <div className="mb-3 flex gap-4 text-sm text-muted-foreground tabular-nums" data-installation-counts>
            <span>{q.data.counts.pending} waiting</span><span>{q.data.counts.enrolled} enrolled</span><span>{q.data.counts.ready} ready</span>
          </div>
          <div className="overflow-x-auto">
            <table className="w-full min-w-[40rem] border-collapse text-sm">
              <thead>
                <tr className="border-b border-divider text-left text-xs text-muted-foreground">
                  {["Node", "Runs", "State", "Scope", "Version", "Seen", ""].map((h) => <th key={h} scope="col" className="h-9 px-3 font-normal">{h}</th>)}
                </tr>
              </thead>
              <tbody className="divide-y divide-divider">{q.data.installations.map((i) => <Row key={i.installation_id} i={i} admin={admin} />)}</tbody>
            </table>
          </div>
          {q.data.installations.length === 0 && <p className="py-12 text-center text-sm text-muted-foreground">No nodes yet.</p>}
          <PagerBar page={q.page} count={q.data.installations.length} total={q.data.pagination.total} hasNext={q.hasNext} go={q.go} />
        </div>
      )}
    </div>
  )
}
