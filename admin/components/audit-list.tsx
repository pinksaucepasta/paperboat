"use client"

import { useSearchParams } from "next/navigation"
import { useState } from "react"
import { CopyIcons, CopyText, copyShown, useCopy } from "@/components/copy-button"
import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { machineHref, RecordLink, regionHref, teamHref, userHref, workspaceHref } from "@/components/links"
import { Copied, Facts } from "@/components/page"
import { Time } from "@/components/time"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { ListTable } from "@/components/list-table"
import { useCan, type Data, type Schemas } from "@/lib/api"
import { capital } from "@/lib/format"
import { useCursorList } from "@/lib/paging"

export type AuditEvent = Schemas["OperatorAuditEvent"]
type Target = AuditEvent["target"]

/** What happened, as a sentence without its subject: "Banned spam@example.net". */
export const sentence = (e: AuditEvent) =>
  capital([e.phrase, e.target.display_name || e.target.name].filter(Boolean).join(" "))

/** Who did it, in words. */
export function actorName({ actor }: AuditEvent): string {
  const who = actor.display_name || actor.email || ""
  if (actor.kind === "system") return "Paperboat"
  if (actor.kind === "directory") return "Directory sync"
  if (actor.kind === "deleted_user") return "Deleted user"
  if (actor.kind === "machine") return who || "A machine"
  if (actor.kind === "api_token") return who ? `${who}, API token` : "API token"
  if (actor.kind === "setup_link") return who ? `${who}, setup link` : "Setup link"
  if (actor.kind === "recipe") return who ? `${who}, recipe` : "Recipe"
  if (actor.kind === "agent") return who ? `${who}, AI agent` : "AI agent"
  return who || "Deleted user"
}

/** Why: the words an operator gave, or why it was refused. */
const why = (e: AuditEvent) =>
  e.reason ? (/^[a-z_.]+$/.test(e.reason) ? capital(e.reason.replaceAll(/[._]/g, " ")) : e.reason) : ""

function targetHref(target: Target): string | undefined {
  if (!target.id) return
  if (
    target.kind === "account" ||
    target.kind === "user" ||
    target.kind === "member" ||
    target.kind === "personal_bucket" ||
    target.kind === "personal_inbox" ||
    target.kind === "personal_recording"
  )
    return userHref(target.id)
  if (target.kind === "team") return teamHref(target.id)
  if (target.kind === "machine" || target.kind === "machine_ssh_target") return machineHref(target.id)
  if (target.kind === "region") return regionHref(target.id)
  if (target.kind === "billing_workspace" && (target.id.startsWith("personal:") || target.id.startsWith("team:")))
    return workspaceHref(target.id)
  if (target.kind === "operator" || target.kind === "operator_mfa") return "/settings?tab=operators"
  if (target.kind === "main_server") return "/servers"
  if (target.kind === "announcement") return "/announcements"
  if (target.kind === "abuse_report") return "/abuse"
  if (target.kind === "plan_settings") return "/settings?tab=plans"
}

function ActorLabel({ event, withEmail }: { event: AuditEvent; withEmail?: boolean }) {
  const people = useCan("people")
  const { actor } = event
  if (["system", "machine", "directory", "deleted_user"].includes(actor.kind)) return actorName(event)
  const suffix =
    actor.kind === "api_token"
      ? ", API token"
      : actor.kind === "setup_link"
        ? ", setup link"
        : actor.kind === "recipe"
          ? ", recipe"
          : actor.kind === "agent"
            ? ", AI agent"
            : ""
  const who = actor.display_name || actor.email
  if (!who) return actor.id ? <Copied value={actor.id} /> : "Deleted user"
  const email = withEmail && actor.display_name && actor.email ? actor.email : ""
  const label = `${who}${email ? ` (${email})` : ""}${suffix}`
  const link = people && actor.kind !== "operator" && actor.id ? userHref(actor.id) : undefined
  return (
    <span className="block truncate" title={label}>
      {link ? <RecordLink href={link}>{who}</RecordLink> : who}
      {email && <span className="text-muted-foreground"> ({email})</span>}
      {suffix}
    </span>
  )
}

function TargetName({ target }: { target: Target }) {
  const href = targetHref(target)
  const label = target.display_name || target.name
  if (!label) return href ? <RecordLink href={href}>{target.id}</RecordLink> : <Copied value={target.id} />
  const shown = target.display_name && target.name ? `${target.display_name} (${target.name})` : label
  return (
    <span className="block truncate" title={shown}>
      {href ? <RecordLink href={href}>{label}</RecordLink> : label}
      {target.display_name && target.name && <span className="text-muted-foreground"> ({target.name})</span>}
    </span>
  )
}

/** The audit log, or the part of it that is about one record: a sentence a row, and everything else in the open row. */
export function AuditList({ filters, empty = "Nothing yet." }: { filters: Record<string, string>; empty?: string }) {
  const page1 = !(useSearchParams().get("after") ?? "").split(",").some(Boolean)
  const [open, setOpen] = useState<AuditEvent>()
  const list = useCursorList<Data<"/v1/admin/audit">>("/v1/admin/audit", filters, {
    refetchMs: page1 && !open ? 30_000 : undefined,
  })
  return (
    <>
      <CursorTable
        what="the audit log"
        list={list}
        rows={(d) => d.items}
        rowKey={(e) => e.id}
        empty={empty}
        columns={[
          {
            header: "What",
            cell: (e) => (
              <Name
                title={sentence(e)}
                onOpen={() => setOpen(e)}
                mark={
                  e.result !== "success" && (
                    <Badge variant="outline" className="font-normal text-destructive trim-cap">
                      {e.result === "denied" ? "Refused" : "Failed"}
                    </Badge>
                  )
                }
              />
            ),
          },
          { header: "Who", className: "hidden w-1/4 sm:table-cell", cell: (e) => <ActorLabel event={e} /> },
          { header: "When", className: "w-36 xl:w-[15%]", cell: (e) => <Time iso={e.occurred_at} relative /> },
        ]}
      />
      {open && <EventDialog event={open} close={() => setOpen(undefined)} />}
    </>
  )
}

/** A setting's value in words. */
function value(v: unknown): string {
  if (v === null || v === undefined || v === "") return "none"
  if (typeof v === "boolean") return v ? "on" : "off"
  return typeof v === "object" ? JSON.stringify(v) : String(v)
}

const fieldName = (field: string) => capital(field.replaceAll("_", " "))

function EventDialog({ event: e, close }: { event: AuditEvent; close: () => void }) {
  const json = useCopy(JSON.stringify(e, null, 2))
  return (
    <Dialog open onOpenChange={(open) => !open && close()}>
      <DialogContent className="max-h-[90svh] gap-4 overflow-y-auto sm:max-w-lg" data-audit-event={e.id}>
        <DialogHeader>
          <DialogTitle>{sentence(e)}</DialogTitle>
        </DialogHeader>
        <Facts
          single
          rows={[
            ["Who", <ActorLabel key="w" event={e} withEmail />],
            ["When", <Time key="t" iso={e.occurred_at} />],
            e.result === "denied" && ["Result", "Refused, nothing changed", true],
            e.result === "failed" && ["Result", "Failed. Check whether it changed.", true],
            why(e) !== "" && ["Reason", why(e), true],
            Boolean(e.note) && ["Internal note", e.note, true],
            Boolean(e.target.id) && ["About", <TargetName key="a" target={e.target} />],
            ...(e.targets ?? [])
              .filter((target) => !e.machine || target.kind !== "machine" || target.id !== e.machine.id)
              .map((target): [string, React.ReactNode] => [
                fieldName(target.kind),
                <TargetName key={target.id} target={target} />,
              ]),
            Boolean(e.machine) && [
              "Machine",
              e.machine && <RecordLink href={machineHref(e.machine.id)}>{e.machine.name}</RecordLink>,
            ],
            Boolean(e.ip) && ["IP address", e.ip],
            Boolean(e.user_agent) && [
              "Browser",
              <CopyText key="b" value={e.user_agent ?? ""} title={e.user_agent} className={copyShown} />,
            ],
            Boolean(e.request_id) && ["Request ID", <Copied key="r" value={e.request_id ?? ""} />],
            typeof e.details?.hostname === "string" &&
              e.details.hostname !== "" && ["Hostname", <Copied key="h" value={e.details.hostname} />],
            typeof e.details?.previous_hostname === "string" &&
              e.details.previous_hostname !== "" && [
                "Previous hostname",
                <Copied key="ph" value={e.details.previous_hostname} />,
              ],
          ]}
        />
        {(e.changes ?? []).length > 0 && (
          <ListTable>
            <thead className="border-b border-divider text-left text-xs text-muted-foreground [&_th]:h-9 [&_th]:font-normal">
              <tr>
                <th>Changed</th>
                <th>Before</th>
                <th>After</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-divider [&_td]:truncate [&_td]:py-2 [&_td]:pr-3 [&_td]:align-top">
              {e.changes?.map((change) => {
                const field = fieldName(change.field)
                const before = value(change.before)
                const after = value(change.after)
                return (
                  <tr key={change.field}>
                    <td title={field}>{field}</td>
                    <td className="text-muted-foreground" title={before}>
                      {before}
                    </td>
                    <td title={after}>{after}</td>
                  </tr>
                )
              })}
            </tbody>
          </ListTable>
        )}
        <DialogFooter>
          <Button variant="outline" size="lg" onClick={json.copy}>
            <CopyIcons copied={json.copied} />
            Copy as JSON
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
