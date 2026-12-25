"use client"

import { StatusDot } from "@/components/status-dot"
import { HoverTip } from "@/components/hover-tip"
import { CheckCircleIcon, CircleNotchIcon, PlusIcon, TrashIcon, WarningCircleIcon } from "@phosphor-icons/react"
import { useMutation } from "@tanstack/react-query"
import { useState } from "react"
import { toast } from "sonner"
import { cleanDomain, domainPattern, domainStatus, type Domain, type Domains, type Tone } from "@/lib/domains"
import { cn } from "@/lib/utils"
import { DnsHealth, DnsRecords } from "@/components/domains/dns-records"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { RowMenus, type Entry } from "@/components/row-menus"
import { Time } from "@/components/time"
import { PanelSection } from "@/components/panel-section"
import { DangerRow, DangerZone, SectionHeading } from "@/components/section"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldError, FieldLabel, FieldTitle } from "@/components/ui/field"
import { Input } from "@/components/input"
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/sheet"
import { ToggleGroup, ToggleGroupItem } from "@/components/toggle-group"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { TableRowsSkeleton } from "@/components/skeletons"
import { useLastCount } from "@/lib/last-count"
import { useShellState } from "@/lib/use-shell-state"
import { ListHead, ListRow, ListTable } from "@/components/list-table"

export function State({ tone, label }: { tone: Tone; label: string }) {
  return (
    <span
      className={cn(
        "flex items-center gap-1.5 text-sm whitespace-nowrap",
        tone === "ok" ? "text-success" : tone === "bad" ? "text-destructive" : "text-muted-foreground",
      )}
    >
      {tone === "ok" ? (
        <CheckCircleIcon weight="fill" className="size-3.5" />
      ) : tone === "bad" ? (
        <WarningCircleIcon weight="fill" className="size-3.5" />
      ) : (
        <CircleNotchIcon className="size-3.5 animate-spin" />
      )}
      <span className="trim-cap">{label}</span>
    </span>
  )
}

export const plural = (count: number, one: string, many: string) => `${count} ${count === 1 ? one : many}`

function usedBy(domain: Domain) {
  if (domain.purpose === "private") return "Your machines and services"
  const uses = [
    domain.used_by.length && plural(domain.used_by.length, "tunnel hostname", "tunnel hostnames"),
    domain.used_by_others && plural(domain.used_by_others, "you can’t see", "you can’t see"),
  ]
  return uses.filter(Boolean).join(", ") || "Not used yet"
}

function Tag({ children }: { children: string }) {
  return (
    <Badge variant="outline" className="font-normal text-muted-foreground">
      {children}
    </Badge>
  )
}

export const inUse = (domain: Domain) => domain.used_by.length + domain.used_by_others > 0

type Row = { hostname: string; domain?: Domain }

/** Domains with their DNS records and state, to add, check and remove: a workspace's own, or those of the whole server. */
export function DomainList({
  title,
  domains,
  empty,
  tunnelDetails,
}: {
  title: string
  domains: Domains
  empty?: string
  /** What the panel of a domain for tunnels says beside its records. */
  tunnelDetails?: (domain: Domain) => React.ReactNode
}) {
  const { list, server, manage } = domains
  const [adding, setAdding] = useShellState("domains/domain-list.tsx:adding", false)
  const [open, setOpen] = useShellState<string>("domains/domain-list.tsx:open")
  const rows: Row[] | undefined = list.data && [
    ...(server ? [{ hostname: server.hostname }] : []),
    ...list.data.map((domain) => ({ hostname: domain.hostname, domain })),
  ]
  const lastRows = useLastCount(`domains:${title}`, rows?.length)
  const selected = list.data?.find((domain) => domain.id === open)
  const uses = domains.purposes.length > 1

  return (
    <section id="domains" className="flex flex-col gap-3">
      <SectionHeading
        title={title}
        action={
          manage && (
            <Button size="lg" onClick={() => setAdding(true)}>
              <PlusIcon data-icon="inline-start" />
              Add domain
            </Button>
          )
        }
      />

      {(list.isPending || (rows && rows.length > 0)) && (
        <ListTable>
          <colgroup>
            <col className={uses ? "w-[44%] sm:w-[30%]" : undefined} />
            {uses && <col className="hidden w-[10%] sm:table-column" />}
            {uses && <col className="hidden md:table-column" />}
            <col className={uses ? "w-[24%]" : "w-32 sm:w-56"} />
            <col className="w-12" />
          </colgroup>
          <ListHead>
            <th>Domain</th>
            {uses && <th className="hidden sm:table-cell">Access</th>}
            {uses && <th className="hidden md:table-cell">Used by</th>}
            <th>Status</th>
            <th aria-label="Actions" />
          </ListHead>
          <tbody className="divide-y divide-divider border-b border-divider">
            {rows ? (
              rows.map((row) => (
                <DomainRow
                  key={row.domain?.id ?? ""}
                  {...row}
                  domains={domains}
                  shown={server && (row.domain ? row.domain.default : !list.data?.some((domain) => domain.default))}
                  onOpen={row.domain && (() => setOpen(row.domain?.id))}
                />
              ))
            ) : (
              <TableRowsSkeleton
                rows={lastRows || 1}
                columns={[
                  { bar: "w-40" },
                  uses && { className: "hidden sm:table-cell", bar: "w-12" },
                  uses && { className: "hidden md:table-cell", bar: "w-28" },
                  { bar: "w-24" },
                  { empty: true },
                ]}
              />
            )}
          </tbody>
        </ListTable>
      )}
      {list.isError && !rows && <LoadError what="domains" error={list.error} retry={() => list.refetch()} />}
      {rows?.length === 0 && <p className="text-sm text-muted-foreground">{empty}</p>}

      {adding && (
        <AddDomainDialog
          domains={domains}
          onClose={() => setAdding(false)}
          onAdded={(id) => {
            setAdding(false)
            setOpen(id)
          }}
        />
      )}
      <Sheet open={Boolean(selected)} onOpenChange={(next) => !next && setOpen(undefined)}>
        <SheetContent className="w-full gap-0 sm:max-w-lg">
          {selected && (
            <DomainPanel
              domain={selected}
              domains={domains}
              tunnelDetails={tunnelDetails}
              onRemoved={() => setOpen(undefined)}
            />
          )}
        </SheetContent>
      </Sheet>
    </section>
  )
}

const works = { tone: "ok", label: "Works" } as const

function DomainRow({
  hostname,
  domain,
  domains,
  shown,
  onOpen,
}: Row & { domains: Domains; shown?: boolean; onOpen?: () => void }) {
  const [removing, setRemoving] = useShellState(`domains/domain-list.tsx:removing:${domain?.id ?? ""}`, false)
  const status = domain ? domainStatus(domain) : works // the server's own has no records to check
  const makeDefault = useMutation({
    mutationFn: async () => domains.server?.makeDefault(domain?.id ?? ""),
    onSuccess: async () => {
      await domains.refresh()
      toast.success(`${hostname} is the default`)
    },
    onError: (error) => errorToast("Couldn’t change the default", error),
  })
  const menu: Entry[] = [
    ...(domains.server && !shown
      ? [
          {
            kind: "item",
            label: "Make default",
            icon: CheckCircleIcon,
            disabled: makeDefault.isPending,
            onSelect: () => makeDefault.mutate(),
          } satisfies Entry,
        ]
      : []),
    ...(domain
      ? [
          {
            kind: "item",
            label: inUse(domain) ? "Remove (in use)" : "Remove",
            icon: TrashIcon,
            destructive: true,
            disabled: inUse(domain),
            onSelect: () => setRemoving(true),
          } satisfies Entry,
        ]
      : []),
  ]
  const name = "min-w-0 truncate-x trim-cap text-left font-mono text-code font-medium"
  const row = (actions?: React.ReactNode) => (
    <ListRow>
      <td>
        <div className="flex h-5 min-w-0 items-center gap-2">
          {onOpen ? (
            <button type="button" onClick={onOpen} className={cn(name, "outline-none after:absolute after:inset-0")}>
              {hostname}
            </button>
          ) : (
            <span className={name}>{hostname}</span>
          )}
          {status.tone === "ok" && <HoverTip label={status.label} content={<StatusDot online letters="small" />} />}
        </div>
      </td>
      {domain && domains.purposes.length > 1 && (
        <>
          <td className="hidden sm:table-cell">
            <Tag>{domain.purpose === "private" ? "Private" : "Public"}</Tag>
          </td>
          <td className="hidden truncate text-muted-foreground md:table-cell">{usedBy(domain)}</td>
        </>
      )}
      <td>
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          {shown && <Tag>Default</Tag>}
          {status.tone !== "ok" && <State tone={status.tone} label={status.label} />}
        </div>
      </td>
      <td className="text-right">{actions}</td>
    </ListRow>
  )
  if (!domains.manage || menu.length === 0) return row()
  return (
    <RowMenus
      label={`Actions for ${hostname}`}
      entries={menu}
      row={row}
      dialogs={domain && <RemoveDomain domain={domain} domains={domains} open={removing} onOpenChange={setRemoving} />}
    />
  )
}

function RemoveDomain({
  domain,
  domains,
  open,
  onOpenChange,
  onRemoved,
}: {
  domain: Domain
  domains: Domains
  open: boolean
  onOpenChange: (open: boolean) => void
  onRemoved?: () => void
}) {
  return (
    <ConfirmAction
      open={open}
      onOpenChange={onOpenChange}
      title={`Remove ${domain.hostname}?`}
      description={`${domain.purpose === "private" ? "Machines stop answering under it and keep their other names." : "Tunnels can no longer use names under it."} Your DNS records stay at your provider.`}
      action="Remove domain"
      pending="Removing…"
      mutation={{
        mutationFn: () => domains.remove(domain.id),
        onSuccess: async () => {
          await domains.refresh()
          toast.success(`${domain.hostname} removed`)
          onRemoved?.()
        },
      }}
    />
  )
}

/** A domain's panel: the DNS records with live status, the certificate, and what uses it. */
function DomainPanel({
  domain,
  domains,
  tunnelDetails,
  onRemoved,
}: {
  domain: Domain
  domains: Domains
  tunnelDetails?: (domain: Domain) => React.ReactNode
  onRemoved: () => void
}) {
  const [removing, setRemoving] = useState(false)
  const status = domainStatus(domain)
  const check = useMutation({
    mutationFn: () => domains.check(domain.id),
    onSuccess: () => domains.refresh(),
    onError: (error) => errorToast("Couldn’t check DNS", error),
  })
  const verified = domain.state === "verified"
  const zone = domains.useZone(domain.hostname)
  return (
    <>
      <SheetHeader className="gap-1 border-b border-divider p-6">
        <SheetTitle className="flex items-center gap-2 font-mono text-base">
          {domain.hostname}
          {status.tone === "ok" && <HoverTip label={status.label} content={<StatusDot online letters="small" />} />}
        </SheetTitle>
        {status.tone !== "ok" && <State tone={status.tone} label={status.label} />}
      </SheetHeader>
      <div className="flex flex-col gap-8 overflow-y-auto p-6">
        <PanelSection
          title="DNS records"
          action={
            <div className="flex items-center gap-2">
              <DnsHealth health={domain.dns_health} />
              <Button variant="secondary" disabled={check.isPending} onClick={() => check.mutate()}>
                {check.isPending ? "Checking…" : "Check now"}
              </Button>
            </div>
          }
        >
          {(!verified || zone) && (
            <p className="text-sm text-muted-foreground">
              {verified ? "Records" : "Add these records"} at your DNS provider
              {zone && (
                <>
                  , in <span className="font-mono text-code text-foreground">{zone}</span>
                </>
              )}
              .
            </p>
          )}
          <DnsRecords domain={domain} useZone={domains.useZone} />
          {domain.dns_failure && <p className="text-sm text-destructive">{domain.dns_failure.message}</p>}
          {domain.last_checked_at && (
            <p className="text-xs text-muted-foreground">
              Checked <Time iso={domain.last_checked_at} relative />
            </p>
          )}
        </PanelSection>

        {domain.purpose === "private" ? <PrivateNames domain={domain} /> : tunnelDetails?.(domain)}

        {domains.manage && (
          <DangerZone>
            <DangerRow
              title="Remove domain"
              description={
                inUse(domain) ? "Remove the hostnames that use it first." : "Your DNS records stay at your provider."
              }
              action="Remove"
              disabled={inUse(domain)}
              onAction={() => setRemoving(true)}
            />
          </DangerZone>
        )}
      </div>
      <RemoveDomain
        domain={domain}
        domains={domains}
        open={removing}
        onOpenChange={setRemoving}
        onRemoved={onRemoved}
      />
    </>
  )
}

/** The names a private domain gives, once its DNS leads there. */
function PrivateNames({ domain }: { domain: Domain }) {
  return (
    <PanelSection title="Names">
      <div className="flex flex-col gap-3 text-sm text-muted-foreground">
        <p>
          <span className="font-mono text-code text-foreground">homelab.{domain.hostname}</span> opens homelab on the
          workspace’s computers and phones. Its other names keep working.
        </p>
        <p>Names with a DNS record of their own, like www, stay as they are.</p>
        <p>On a phone, install the certificate once, from the Paperboat app. It is for every domain.</p>
      </div>
    </PanelSection>
  )
}

/** What a domain can be added for; it cannot be changed later. */
const purposes = {
  tunnels: { text: "Public addresses for your tunnels, like", name: "app", example: "dev.example.com" },
  private: {
    text: "Names only a workspace’s own computers and phones open, like",
    name: "homelab",
    example: "home.example.com",
  },
}

function AddDomainDialog({
  domains,
  onClose,
  onAdded,
}: {
  domains: Domains
  onClose: () => void
  onAdded: (id: string) => void
}) {
  const [draft, setDraft] = useShellState("domains/domain-list.tsx:draft", "")
  const [purpose, setPurpose] = useShellState("domains/domain-list.tsx:purpose", domains.purposes[0])
  const example = purposes[purpose].example
  const name = cleanDomain(draft)
  const problem = name && !domainPattern.test(name) ? `Enter a domain like example.com or ${example}` : undefined
  const add = useMutation({
    mutationFn: () => domains.add(name, purpose),
    onSuccess: async (domain) => {
      await domains.refresh()
      onAdded(domain.id)
    },
  })
  return (
    <Dialog open onOpenChange={(next) => !next && !add.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Add a domain</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (name && !problem) add.mutate()
          }}
        >
          <Field className="gap-1.5">
            {domains.purposes.length > 1 && (
              <>
                <FieldTitle>Use it for</FieldTitle>
                <ToggleGroup
                  value={[purpose]}
                  onValueChange={(next) => {
                    if (!next[0]) return
                    setPurpose(next[0] as Domain["purpose"])
                    add.reset()
                  }}
                  variant="segmented"
                  disabled={add.isPending}
                  aria-label="Use it for"
                >
                  <ToggleGroupItem value="tunnels">Tunnels</ToggleGroupItem>
                  <ToggleGroupItem value="private">Private access</ToggleGroupItem>
                </ToggleGroup>
              </>
            )}
            <p className="text-xs text-muted-foreground">
              {purposes[purpose].text}{" "}
              <span className="inline-block max-w-full font-mono wrap-anywhere">
                {purposes[purpose].name}.{name && !problem ? name : example}
              </span>
            </p>
          </Field>
          <Field data-invalid={Boolean(problem || add.isError)} className="gap-1.5">
            <FieldLabel htmlFor="domain-name">Domain</FieldLabel>
            <Input
              id="domain-name"
              autoFocus
              placeholder={example}
              value={draft}
              onChange={(event) => setDraft(event.target.value)}
              aria-invalid={Boolean(problem)}
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
            />
            {(problem || add.isError) && (
              <FieldError>{problem ?? (add.error ? <ErrorMessage error={add.error} /> : undefined)}</FieldError>
            )}
          </Field>
          <DialogFooter>
            <Button type="button" variant="secondary" size="lg" onClick={onClose} disabled={add.isPending}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={!name || Boolean(problem) || add.isPending}>
              {add.isPending ? "Adding…" : "Add domain"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
