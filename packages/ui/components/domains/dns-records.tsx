"use client"

import { CheckCircleIcon, CircleNotchIcon, WarningCircleIcon, WarningIcon } from "@phosphor-icons/react"
import { CommandBlock } from "@/components/command-block"
import { recordName, type Domain, type DomainRecord, type Domains } from "@/lib/domains"
import { cn } from "@/lib/utils"

type RecordStatus = DomainRecord["record_status"]

const purposes: Record<string, string> = {
  verification: "Proves you control the domain",
  routing: "Needed to serve names under it",
  region_routing: "Leads to your TCP and UDP tunnels in this region",
  apex_routing: "Serves the domain itself",
  private_access: "Leads names under it to your computers",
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
export function DnsHealth({ health }: { health: Domain["dns_health"] }) {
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

/** What the user must do about a record, in a sentence. Nothing for a verified or pending one. */
function problem(record: DomainRecord, all: DomainRecord[]): string | undefined {
  if (record.purpose === "verification") return undefined // the domain's dns_failure message already says it
  if (record.record_status === "missing" && record.purpose === "private_access")
    return "Not in DNS yet. Names under this domain open once it is."
  if (record.record_status === "missing" && record.purpose === "region_routing")
    return "Not in DNS yet. Until it is, TCP and UDP tunnels in this region are at your node’s IP address."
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
function NameAndValue({ record, useZone }: { record: DomainRecord } & Pick<Domains, "useZone">) {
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
function Record({ record, all, useZone }: { record: DomainRecord; all: DomainRecord[] } & Pick<Domains, "useZone">) {
  const note = problem(record, all)
  return (
    <div className="flex flex-col gap-1.5" data-dns-record={record.purpose}>
      <div className="flex min-h-5 items-center justify-between gap-3">
        <p className="text-xs text-muted-foreground">
          {record.record_status === "not_checked"
            ? `Optional: only to use ${record.name} itself`
            : (purposes[record.purpose] ?? record.purpose)}
        </p>
        {record.record_status !== "not_checked" && <Pill status={record.record_status} />}
      </div>
      <dl className="grid grid-cols-[3rem_minmax(0,1fr)] items-center gap-x-3 gap-y-1.5 text-sm">
        <dt className="text-muted-foreground">Type</dt>
        <dd className="font-mono text-code">{record.type === "ANAME" ? "ALIAS / ANAME" : record.type}</dd>
        <NameAndValue record={record} useZone={useZone} />
      </dl>
      {record.type === "ANAME" && (
        <p data-dns-apex-note className="text-sm text-muted-foreground">
          A root domain cannot have a CNAME. Use your provider&apos;s ALIAS, ANAME or CNAME flattening to {record.value}
          ; without one, add{" "}
          {record.addresses?.length ? "these" : "A and AAAA records with the addresses it resolves to"}.
          {record.addresses?.map((address) => (
            <span key={address} className="block truncate font-mono text-code" title={address}>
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

/** The expected records. The root-domain record is optional, and checked only once something uses the root domain. */
export function DnsRecords({ domain, useZone }: { domain: Domain } & Pick<Domains, "useZone">) {
  return domain.records.map((record) => (
    <Record
      key={`${record.name}-${record.type}-${record.value}`}
      record={record}
      all={domain.records}
      useZone={useZone}
    />
  ))
}
