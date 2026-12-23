"use client"

import { CheckCircleIcon, CircleNotchIcon, PlusIcon, TrashIcon, WarningCircleIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useEffect, useState } from "react"
import { toast } from "sonner"
import { managesWorkspace, useApiQuery, useWorkspace } from "@/lib/api"
import { useZone } from "@/lib/dns-zone"
import { cleanDomain, domainPattern } from "@/lib/domains"
import {
  addWorkspaceDomain,
  checkWorkspaceDomain,
  domainStatus,
  removeWorkspaceDomain,
  workspaceDomainsQuery,
  type Tone,
  type WorkspaceDomain,
} from "@/lib/workspace-domains"
import { queryKeys } from "@/lib/query-keys"
import { cn } from "@/lib/utils"
import { DnsHealth, DnsRecords } from "@/components/domains/dns-records"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { RowMenus, type Entry } from "@/components/row-menus"
import { Time } from "@/components/time"
import { SectionHeading } from "@/components/section"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldError, FieldLabel, FieldTitle } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { TableRowsSkeleton } from "@/components/skeletons"
import { useLastCount } from "@/lib/last-count"
import { useShellState } from "@/lib/use-shell-state"

/*
 * Domains you add to the workspace once (ngrok reserved domains, Vercel team domains), each for one purpose. For tunnels:
 * verified by one _acme-challenge CNAME, then any name under it serves tunnels and previews with HTTPS from the domain's
 * certificate. For private access: your machines' names under it, which only the workspace's computers and phones open.
 */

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

const plural = (count: number, one: string, many: string) => `${count} ${count === 1 ? one : many}`

function usedBy(domain: WorkspaceDomain) {
  if (domain.purpose === "private") return "Your machines and services"
  const uses = [
    domain.used_by.length && plural(domain.used_by.length, "tunnel hostname", "tunnel hostnames"),
    domain.used_by_others && plural(domain.used_by_others, "you can’t see", "you can’t see"),
  ]
  return uses.filter(Boolean).join(", ") || "Not used yet"
}

function Access({ kind }: { kind: "Private" | "Public" }) {
  return (
    <Badge variant="outline" className="font-normal text-muted-foreground">
      {kind}
    </Badge>
  )
}

const inUse = (domain: WorkspaceDomain) => domain.used_by.length + domain.used_by_others > 0

const columns = (
  <>
    <colgroup>
      <col className="w-[44%] sm:w-[30%]" />
      <col className="hidden w-[10%] sm:table-column" />
      <col className="hidden md:table-column" />
      <col className="w-[24%]" />
      <col className="w-12" />
    </colgroup>
    <thead className="border-b border-divider text-left text-xs text-muted-foreground">
      <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
        <th>Domain</th>
        <th className="hidden sm:table-cell">Access</th>
        <th className="hidden md:table-cell">Used by</th>
        <th>Status</th>
        <th aria-label="Actions" />
      </tr>
    </thead>
  </>
)

/** The domains you added, as part of the Network page (the default addresses are listed above it). */
export function DomainList() {
  const workspace = useWorkspace()
  const ws = workspace?.id ?? ""
  const list = useApiQuery({ ...workspaceDomainsQuery(ws), enabled: Boolean(workspace) })
  const [adding, setAdding] = useShellState("domains/domain-list.tsx:adding", false)
  const [open, setOpen] = useShellState<string>("domains/domain-list.tsx:open")
  const lastRows = useLastCount(`network/domains:${workspace?.id ?? ""}`, list.data?.length)
  const selected = list.data?.find((domain) => domain.id === open)
  // The workspace says which domain machine names are shown under; it is read again when that domain changes here.
  const queryClient = useQueryClient()
  const own = list.data?.find((domain) => domain.purpose === "private")
  const ownState = list.data && (own ? `${own.hostname} ${domainStatus(own).label}` : "")
  useEffect(() => {
    if (ownState !== undefined) void queryClient.invalidateQueries({ queryKey: queryKeys.workspaces })
  }, [ownState, queryClient])

  return (
    <section id="domains" className="flex flex-col gap-3">
      <SectionHeading
        title="Your domains"
        action={
          managesWorkspace(workspace) && (
            <Button size="lg" onClick={() => setAdding(true)}>
              <PlusIcon data-icon="inline-start" />
              Add domain
            </Button>
          )
        }
      />

      {(list.isPending || (list.data && list.data.length > 0)) && (
        <table className="w-full table-fixed text-sm">
          {columns}
          <tbody className="divide-y divide-divider border-b border-divider">
            {list.isPending ? (
              <TableRowsSkeleton
                rows={lastRows || 1}
                columns={[
                  { bar: "w-40" },
                  { className: "hidden sm:table-cell", bar: "w-12" },
                  { className: "hidden md:table-cell", bar: "w-28" },
                  { bar: "w-24" },
                  { empty: true },
                ]}
              />
            ) : (
              list.data?.map((domain) => (
                <DomainRow key={domain.id} domain={domain} onOpen={() => setOpen(domain.id)} />
              ))
            )}
          </tbody>
        </table>
      )}
      {list.isError && <LoadError what="domains" error={list.error} retry={() => list.refetch()} />}
      {list.data?.length === 0 && (
        <p className="text-sm text-muted-foreground">
          {managesWorkspace(workspace)
            ? "Add your own domain once, then use names under it for your tunnels or your machines."
            : "None yet. An owner or admin of the team can add one."}
        </p>
      )}

      {adding && (
        <AddDomainDialog
          onClose={() => setAdding(false)}
          onAdded={(id) => {
            setAdding(false)
            setOpen(id)
          }}
        />
      )}
      <Sheet open={Boolean(selected)} onOpenChange={(next) => !next && setOpen(undefined)}>
        <SheetContent className="w-full gap-0 sm:max-w-lg">
          {selected && <DomainPanel domain={selected} onRemoved={() => setOpen(undefined)} />}
        </SheetContent>
      </Sheet>
    </section>
  )
}

function DomainRow({ domain, onOpen }: { domain: WorkspaceDomain; onOpen: () => void }) {
  const [removing, setRemoving] = useShellState(`domains/domain-list.tsx:removing:${domain.id}`, false)
  const status = domainStatus(domain)
  const menu: Entry[] = [
    {
      kind: "item",
      label: inUse(domain) ? "Remove (in use)" : "Remove",
      icon: TrashIcon,
      destructive: true,
      disabled: inUse(domain),
      onSelect: () => setRemoving(true),
    },
  ]
  return (
    <RowMenus
      label={`Actions for ${domain.hostname}`}
      entries={menu}
      row={(actions) => (
        <tr className="group relative transition-colors hover:bg-surface data-popup-open:bg-surface [&>td]:h-14 [&>td]:px-3">
          <td>
            <button
              type="button"
              onClick={onOpen}
              className="max-w-full truncate-x text-left font-mono text-code font-medium outline-none trim-cap after:absolute after:inset-0"
            >
              {domain.hostname}
            </button>
          </td>
          <td className="hidden sm:table-cell">
            <Access kind={domain.purpose === "private" ? "Private" : "Public"} />
          </td>
          <td className="hidden truncate text-muted-foreground md:table-cell">{usedBy(domain)}</td>
          <td>
            <State tone={status.tone} label={status.label} />
          </td>
          <td className="text-right">{actions}</td>
        </tr>
      )}
      dialogs={<RemoveDomain domain={domain} open={removing} onOpenChange={setRemoving} />}
    />
  )
}

function RemoveDomain({
  domain,
  open,
  onOpenChange,
  onRemoved,
}: {
  domain: WorkspaceDomain
  open: boolean
  onOpenChange: (open: boolean) => void
  onRemoved?: () => void
}) {
  const workspace = useWorkspace()
  const queryClient = useQueryClient()
  return (
    <ConfirmAction
      open={open}
      onOpenChange={onOpenChange}
      title={`Remove ${domain.hostname}?`}
      description={`${domain.purpose === "private" ? "Your machines stop answering under it and keep their Paperboat names." : "Tunnels can no longer use names under it."} Your DNS records stay at your provider.`}
      action="Remove domain"
      pending="Removing…"
      mutation={{
        mutationFn: () => removeWorkspaceDomain(workspace?.id ?? "", domain.id),
        onSuccess: async () => {
          await queryClient.invalidateQueries({ queryKey: ["workspace-domains"] })
          toast.success(`${domain.hostname} removed`)
          onRemoved?.()
        },
      }}
    />
  )
}

/** A domain's panel: the DNS records with live status, the certificate, and what uses it. */
function DomainPanel({ domain, onRemoved }: { domain: WorkspaceDomain; onRemoved: () => void }) {
  const manage = managesWorkspace(useWorkspace())
  const workspace = useWorkspace()
  const queryClient = useQueryClient()
  const [removing, setRemoving] = useState(false)
  const status = domainStatus(domain)
  const check = useMutation({
    mutationFn: () => checkWorkspaceDomain(workspace?.id ?? "", domain.id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["workspace-domains"] }),
    onError: (error) => errorToast("Couldn’t check DNS", error),
  })
  const verified = domain.state === "verified"
  const zone = useZone(domain.hostname)
  return (
    <>
      <SheetHeader className="gap-1 border-b border-divider p-6">
        <SheetTitle className="font-mono text-base">{domain.hostname}</SheetTitle>
        <State tone={status.tone} label={status.label} />
      </SheetHeader>
      <div className="flex flex-col gap-8 overflow-y-auto p-6">
        <PanelSection
          title="DNS records"
          action={
            <div className="flex items-center gap-2">
              <DnsHealth health={domain.dns_health} />
              <Button variant="secondary" size="sm" disabled={check.isPending} onClick={() => check.mutate()}>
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
          <DnsRecords domain={domain} />
          {domain.dns_failure && <p className="text-sm text-destructive">{domain.dns_failure.message}</p>}
          {domain.last_checked_at && (
            <p className="text-xs text-muted-foreground">
              Checked <Time iso={domain.last_checked_at} relative />
            </p>
          )}
        </PanelSection>

        {domain.purpose === "private" ? <PrivateNames domain={domain} /> : <PublicNames domain={domain} />}

        {manage && (
          <div className="flex flex-wrap items-center gap-4 rounded-lg bg-destructive/5 p-4 dark:bg-destructive/10">
            <div className="flex min-w-0 flex-1 flex-col gap-0.5">
              <p className="text-sm font-medium">Remove domain</p>
              <p className="text-sm text-muted-foreground">
                {inUse(domain)
                  ? "Remove the hostnames that use it first."
                  : "Your DNS records stay at your provider."}
              </p>
            </div>
            <Button
              variant="secondary"
              disabled={inUse(domain)}
              className="bg-background text-destructive hover:bg-background/70 dark:bg-white/10 dark:hover:bg-white/15"
              onClick={() => setRemoving(true)}
            >
              Remove
            </Button>
          </div>
        )}
      </div>
      <RemoveDomain domain={domain} open={removing} onOpenChange={setRemoving} onRemoved={onRemoved} />
    </>
  )
}

/** The names a private domain gives, once its DNS leads there. */
function PrivateNames({ domain }: { domain: WorkspaceDomain }) {
  return (
    <PanelSection title="Names">
      <div className="flex flex-col gap-3 text-sm text-muted-foreground">
        <p>
          <span className="font-mono text-code text-foreground">homelab.{domain.hostname}</span> opens homelab on this
          workspace’s computers and phones. Paperboat names keep working.
        </p>
        <p>Names with a DNS record of their own, like www, stay as they are.</p>
        <p>On a phone, install the domain’s certificate once, from the Paperboat app.</p>
      </div>
    </PanelSection>
  )
}

/** A tunnels domain's certificate, and what uses its names. */
function PublicNames({ domain }: { domain: WorkspaceDomain }) {
  const verified = domain.state === "verified"
  return (
    <>
      <PanelSection title="Certificate">
        <p className="text-sm text-muted-foreground">
          {domain.certificate.state === "ready" && domain.certificate.expires_at ? (
            <>
              Covers {domain.hostname} and every name under it until <Time iso={domain.certificate.expires_at} />.
            </>
          ) : domain.certificate.state === "failed" ? (
            <span className="text-destructive">
              {domain.certificate.failure?.message ?? "Couldn’t be issued yet."}
            </span>
          ) : verified ? (
            "Being issued for the domain and every name under it."
          ) : (
            "Issued once the domain is verified."
          )}
        </p>
      </PanelSection>

      <PanelSection title="Used by">
        {inUse(domain) ? (
          <ul className="flex flex-col divide-y divide-divider border-y border-divider">
            {domain.used_by.map((use) => (
              <li key={`${use.kind}-${use.hostname}`} className="flex min-h-11 items-center gap-3 text-sm">
                <span className="min-w-0 flex-1 truncate font-mono text-code">{use.hostname}</span>
                {use.kind === "tunnel" ? (
                  <Link
                    href={`/tunnels/${encodeURIComponent(use.id)}`}
                    className="truncate text-muted-foreground hover:text-foreground"
                  >
                    Tunnel {use.name}
                  </Link>
                ) : (
                  <Link
                    href={`/previews/${encodeURIComponent(use.id)}`}
                    className="truncate text-muted-foreground hover:text-foreground"
                  >
                    Temporary tunnel
                  </Link>
                )}
              </li>
            ))}
            {domain.used_by_others > 0 && (
              <li className="flex min-h-11 items-center text-sm text-muted-foreground">
                {domain.used_by.length ? "and " : ""}
                {plural(domain.used_by_others, "other", "others")} you can’t see
              </li>
            )}
          </ul>
        ) : (
          <p className="text-sm text-muted-foreground">
            {verified ? (
              <>
                Use names like <span className="font-mono text-code text-foreground">app.{domain.hostname}</span> in a
                tunnel’s address.
              </>
            ) : (
              "Tunnels can use names under it once it’s verified."
            )}
          </p>
        )}
      </PanelSection>
    </>
  )
}

function PanelSection({
  title,
  action,
  children,
}: {
  title: string
  action?: React.ReactNode
  children: React.ReactNode
}) {
  return (
    <section className="flex flex-col gap-3">
      <div className="flex min-h-6 items-center justify-between gap-3">
        <h3 className="text-sm font-medium">{title}</h3>
        {action}
      </div>
      {children}
    </section>
  )
}

/** What a domain can be added for; it cannot be changed later. */
const purposes = {
  tunnels: { text: "Public addresses for your tunnels, like", name: "app", example: "dev.example.com" },
  private: { text: "Names only your own computers and phones open, like", name: "homelab", example: "home.example.com" },
}

function AddDomainDialog({ onClose, onAdded }: { onClose: () => void; onAdded: (id: string) => void }) {
  const workspace = useWorkspace()
  const queryClient = useQueryClient()
  const [draft, setDraft] = useShellState("domains/domain-list.tsx:draft", "")
  const [purpose, setPurpose] = useShellState<WorkspaceDomain["purpose"]>("domains/domain-list.tsx:purpose", "tunnels")
  const example = purposes[purpose].example
  const name = cleanDomain(draft)
  const problem = name && !domainPattern.test(name) ? `Enter a domain like example.com or ${example}` : undefined
  const add = useMutation({
    mutationFn: () => addWorkspaceDomain(workspace?.id ?? "", name, purpose),
    onSuccess: async (domain) => {
      await queryClient.invalidateQueries({ queryKey: ["workspace-domains"] })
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
            <FieldTitle>Use it for</FieldTitle>
            <ToggleGroup
              value={[purpose]}
              onValueChange={(next) => {
                if (!next[0]) return
                setPurpose(next[0] as WorkspaceDomain["purpose"])
                add.reset()
              }}
              variant="segmented"
              disabled={add.isPending}
              aria-label="Use it for"
            >
              <ToggleGroupItem value="tunnels">Tunnels</ToggleGroupItem>
              <ToggleGroupItem value="private">Private access</ToggleGroupItem>
            </ToggleGroup>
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
