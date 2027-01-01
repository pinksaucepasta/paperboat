"use client"

import { Fragment } from "react"
import { CaretRightIcon, CheckCircleIcon, CircleNotchIcon, WarningCircleIcon, WarningIcon } from "@phosphor-icons/react"
import { CommandBlock } from "@/components/command-block"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { Skeleton } from "@/components/ui/skeleton"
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
  root_cname: {
    label: "CNAME on root",
    tone: "bg-amber-500/15 text-amber-700",
    icon: <WarningIcon weight="fill" />,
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
function problem(record: DomainRecord): string | undefined {
  if (record.purpose === "verification") return undefined // the domain's dns_failure message already says it
  if (record.record_status === "missing" && record.purpose === "private_access")
    return "Not in DNS yet. Names under this domain open once it is."
  if (record.record_status === "missing" && record.purpose === "region_routing")
    return "Not in DNS yet. TCP and UDP tunnels on your own nodes in this region need it."
  if (record.record_status === "missing") return "Not in DNS yet. Names under this domain work once it is."
  if (record.record_status !== "wrong_address") return undefined
  const stray = record.observed_values.filter((value) => value !== record.value)
  const values = stray.length ? stray : record.observed_values
  return `DNS returns ${values.join(", ")} for this name. Change the record to ${record.value}.`
}

/** What to copy into the DNS provider, inside a `dl` of two columns. */
function NameAndValue({ record, useZone }: { record: DomainRecord } & Pick<Domains, "useZone">) {
  const zone = useZone(record.name.replace(/^[*_][^.]*\./, ""))
  return (
    <>
      <dt className="text-muted-foreground">Name</dt>
      <dd className="min-w-0">
        {zone === undefined ? (
          // The height of the line that takes its place: a name that gets shorter could be copied as it was.
          <Skeleton className="h-[calc(1.625*0.75rem+1.5rem)] rounded-lg" />
        ) : (
          <CommandBlock command={recordName(record.name, zone)} label="Copy name" />
        )}
      </dd>
      <dt className="text-muted-foreground">Value</dt>
      <dd className="min-w-0">
        <CommandBlock command={record.value} label="Copy value" />
      </dd>
    </>
  )
}

/** One expected DNS record with its status. Name and value stay whole on one line and copy on click. */
function Record({ record, useZone }: { record: DomainRecord } & Pick<Domains, "useZone">) {
  // The root record's line and wrong-record notes (e.g. Cloudflare proxy) are the server's, the same as pb prints.
  const note = record.apex_note ?? record.note ?? problem(record)
  const details = (
    <>
      <dl className="grid grid-cols-[3rem_minmax(0,1fr)] items-center gap-x-3 gap-y-1.5 text-sm">
        <dt className="text-muted-foreground">Type</dt>
        <dd className="font-mono text-code">{record.type === "ANAME" ? "ALIAS / ANAME" : record.type}</dd>
        <NameAndValue record={record} useZone={useZone} />
      </dl>
      {note && (
        <p
          {...{ [record.apex_note ? "data-dns-apex-note" : "data-dns-note"]: true }}
          className={cn(
            "text-sm",
            record.record_status === "wrong_address"
              ? "text-destructive"
              : record.record_status === "root_cname"
                ? "text-amber-700"
                : "text-muted-foreground",
          )}
        >
          {note}
        </p>
      )}
    </>
  )
  if (record.record_status === "not_checked")
    return (
      <Collapsible className="group flex flex-col gap-1.5" data-dns-record={record.purpose}>
        <CollapsibleTrigger className="flex min-h-5 cursor-pointer items-center gap-1.5 rounded-sm text-left text-xs text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30">
          <CaretRightIcon className="size-3.5 shrink-0 group-data-open:rotate-90" aria-hidden />
          {`Optional: only to use ${record.name} itself`}
        </CollapsibleTrigger>
        <CollapsibleContent className="flex flex-col gap-1.5">{details}</CollapsibleContent>
      </Collapsible>
    )
  return (
    <div className="flex flex-col gap-1.5" data-dns-record={record.purpose}>
      <div className="flex min-h-5 items-center justify-between gap-3">
        <p className="text-xs text-muted-foreground">{purposes[record.purpose] ?? record.purpose}</p>
        <Pill status={record.record_status} />
      </div>
      {details}
    </div>
  )
}

/** The expected records. The root-domain record is optional, and checked only once something uses the root domain. */
export function DnsRecords({ domain, useZone }: { domain: Domain } & Pick<Domains, "useZone">) {
  const note = domain.routing_note && (
    <p data-dns-routing-note className="text-sm text-muted-foreground">
      {domain.routing_note}
    </p>
  )
  const afterVerification = domain.records.findIndex((record) => record.purpose === "verification")
  return (
    <>
      {note && afterVerification < 0 && note}
      {domain.records.map((record, index) => (
        <Fragment key={`${record.name}-${record.type}-${record.value}`}>
          <Record record={record} useZone={useZone} />
          {note && index === afterVerification && note}
        </Fragment>
      ))}
    </>
  )
}
