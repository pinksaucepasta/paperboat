"use client"

import { CheckCircleIcon, CircleNotchIcon, WarningCircleIcon, WarningIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { CommandBlock } from "@/components/add-machine-dialog"
import { useApiQuery, useWorkspace } from "@/lib/api"
import { recordName, useZone } from "@/lib/dns-zone"
import { cn } from "@/lib/utils"
import { workspaceDomainsQuery, type WorkspaceDomain } from "@/lib/workspace-domains"

type DomainRecord = WorkspaceDomain["records"][number]
type RecordStatus = DomainRecord["record_status"]

const purposes: Record<string, string> = {
  verification: "Proves you control the domain",
  routing: "Needed to serve names under it",
  apex_routing: "Serves the domain itself",
  port_routing: "Leads this name to its TCP or UDP tunnel",
  private_access: "Leads every name under it to the computer that asks",
}

const pills: Record<Exclude<RecordStatus, "not_checked">, { label: string; tone: string; icon: React.ReactNode }> = {
  verified: {
    label: "Verified",
    tone: "bg-success/10 text-success",
    icon: <CheckCircleIcon weight="fill" />,
  },
  wrong_address: {
    label: "Wrong address",
    tone: "bg-destructive/10 text-destructive",
    icon: <WarningCircleIcon weight="fill" />,
  },
  missing: {
    label: "Missing",
    tone: "bg-amber-500/15 text-amber-700",
    icon: <WarningIcon weight="fill" />,
  },
  pending: {
    label: "Checking",
    tone: "bg-muted text-muted-foreground",
    icon: <CircleNotchIcon className="animate-spin" />,
  },
}

function Pill({ status, label }: { status: keyof typeof pills; label?: string }) {
  const pill = pills[status]
  return (
    <span
      data-dns-status={status}
      className={cn(
        "inline-flex h-5 shrink-0 items-center gap-1 rounded-full px-2 text-xs font-medium whitespace-nowrap [&>svg]:size-3",
        pill.tone,
      )}
    >
      {pill.icon}
      {label ?? pill.label}
    </span>
  )
}

/** The header summary for a domain's DNS: Healthy only when every checked record is verified. */
export function DnsHealth({ health }: { health: WorkspaceDomain["dns_health"] }) {
  const status = {
    healthy: "verified",
    wrong_address: "wrong_address",
    missing: "missing",
    checking: "pending",
  } as const
  return (
    <span data-dns-health={health}>
      <Pill status={status[health]} label={health === "healthy" ? "Healthy" : undefined} />
    </span>
  )
}

/**
 * The DNS badge of a tunnel's or preview's own domain: its entry in the Domains list (the same name, or the entry it sits
 * under: the longest one), so the status is the list's. Without an entry it offers to add the domain there.
 * `hideHealthy`: the row already shows something that keeps the name from working, which healthy DNS would contradict.
 */
export function BindingDns({ hostname, hideHealthy }: { hostname: string; hideHealthy?: boolean }) {
  const workspace = useWorkspace()
  const list = useApiQuery({ ...workspaceDomainsQuery(workspace?.id ?? ""), enabled: Boolean(workspace) })
  if (!list.data) return null
  const name = hostname.replace(/^\*\./, "")
  const entry = list.data
    .filter((domain) => name === domain.hostname || name.endsWith(`.${domain.hostname}`))
    .sort((a, b) => b.hostname.length - a.hostname.length)[0]
  // A TCP or UDP name has a record of its own; its state is that record's.
  const own = entry?.records.find((record) => record.purpose === "port_routing" && record.name === name)
  const status = own && own.record_status !== "not_checked" ? own.record_status : undefined
  if (hideHealthy && (status ? status === "verified" : entry?.dns_health === "healthy")) return null
  return (
    <Link
      href="/network/domains#domains"
      aria-label={entry ? `DNS records of ${entry.hostname}` : `Add ${name} on the Network page`}
      className="shrink-0 rounded-full text-xs whitespace-nowrap outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
    >
      {status ? (
        <span data-dns-record-of={name}>
          <Pill status={status} label={status === "verified" ? "Healthy" : undefined} />
        </span>
      ) : entry ? (
        <DnsHealth health={entry.dns_health} />
      ) : (
        <span data-dns-not-added className="text-muted-foreground underline-offset-2 hover:underline">
          Add to domains
        </span>
      )}
    </Link>
  )
}

/** What the user must do about a record, in a sentence. Nothing for a verified or pending one. */
function problem(record: DomainRecord, all: DomainRecord[]): string | undefined {
  if (record.purpose === "verification") return undefined // the domain's dns_failure message already says it
  if (record.record_status === "missing" && record.purpose === "port_routing")
    return "Not in DNS yet. Connections to this name can fail until it is."
  if (record.record_status === "missing" && record.purpose === "private_access")
    return "Not in DNS yet. Names under this domain open once it is."
  if (record.record_status === "missing")
    return "Not in DNS yet. Names still work through your other records, with one fewer address to reach them at."
  if (record.record_status !== "wrong_address") return undefined
  // Offending values are those DNS returns that none of the expected records for this name has.
  const expected = new Set(
    all.filter((other) => other.name === record.name).flatMap((other) => [other.value, ...(other.addresses ?? [])]),
  )
  const stray = record.observed_values.filter((value) => !expected.has(value))
  const values = stray.length ? stray : record.observed_values
  if (record.purpose === "private_access")
    return `DNS returns ${values.join(", ")} for this name. It needs ${record.value} and nothing else: change it at your DNS provider.`
  return `DNS returns ${values.join(", ")} for this name, which ${values.length === 1 ? "is not one of your region machines" : "are not your region machines"}. Visitors sent there fail: remove ${values.length === 1 ? "it" : "them"} at your DNS provider.`
}

/** What to copy into the DNS provider, inside a `dl` of two columns. */
function NameAndValue({ record }: { record: DomainRecord }) {
  const zone = useZone(record.name.replace(/^[*_][^.]*\./, ""))
  return (
    <>
      <dt className="text-muted-foreground">Name</dt>
      <dd className="min-w-0">
        <CommandBlock command={recordName(record.name, zone)} label="Copy name" />
      </dd>
      <dt className="text-muted-foreground">Value</dt>
      <dd className="min-w-0">
        <CommandBlock command={record.value} label="Copy value" />
      </dd>
    </>
  )
}

/** One expected DNS record with its status. Name and value stay whole on one line and copy on click. */
function Record({ record, all }: { record: DomainRecord; all: DomainRecord[] }) {
  const note = problem(record, all)
  return (
    <div className="flex flex-col gap-1.5" data-dns-record={record.purpose}>
      <div className="flex min-h-5 items-center justify-between gap-3">
        <p className="text-xs text-muted-foreground">{purposes[record.purpose] ?? record.purpose}</p>
        {record.record_status !== "not_checked" && <Pill status={record.record_status} />}
      </div>
      <dl className="grid grid-cols-[3rem_minmax(0,1fr)] items-center gap-x-3 gap-y-1.5 text-sm">
        <dt className="text-muted-foreground">Type</dt>
        <dd className="font-mono text-code">{record.type === "ANAME" ? "ALIAS / ANAME" : record.type}</dd>
        <NameAndValue record={record} />
      </dl>
      {record.type === "ANAME" && (
        <p data-dns-apex-note className="text-sm text-muted-foreground">
          A root domain cannot have a CNAME. Use your provider&apos;s ALIAS, ANAME or CNAME flattening to {record.value}
          ; without one, add{" "}
          {record.addresses?.length ? "these" : "A and AAAA records with the addresses it resolves to"}.
          {record.addresses?.map((address) => (
            <span key={address} className="block font-mono text-code break-all">
              {address.includes(":") ? "AAAA" : "A"} {address}
            </span>
          ))}
        </p>
      )}
      {note && (
        <p
          data-dns-note
          className={cn(
            "text-sm",
            record.record_status === "wrong_address" ? "text-destructive" : "text-muted-foreground",
          )}
        >
          {note}
        </p>
      )}
    </div>
  )
}

/** The record a TCP or UDP name still needs beside its domain's own; nothing on your own edges, where those serve it. */
export function PortDnsRecord({ hostname }: { hostname: string }) {
  const workspace = useWorkspace()
  const list = useApiQuery({ ...workspaceDomainsQuery(workspace?.id ?? ""), enabled: Boolean(workspace) })
  const record = list.data
    ?.flatMap((domain) => domain.records)
    .find((each) => each.purpose === "port_routing" && each.name === hostname)
  if (!record || record.record_status === "verified") return null
  return (
    <div className="flex flex-col gap-2 rounded-lg border p-3 text-left">
      <p className="text-xs font-medium text-foreground">Add this {record.type} record at your DNS provider</p>
      <dl className="grid grid-cols-[3rem_minmax(0,1fr)] items-center gap-x-3 gap-y-1.5 text-sm">
        <NameAndValue record={record} />
      </dl>
    </div>
  )
}

/** The expected records. The root-domain record is optional: it shows only once something uses the root domain. */
export function DnsRecords({ domain }: { domain: WorkspaceDomain }) {
  return domain.records
    .filter((record) => record.record_status !== "not_checked")
    .map((record) => (
      <Record key={`${record.name}-${record.type}-${record.value}`} record={record} all={domain.records} />
    ))
}
