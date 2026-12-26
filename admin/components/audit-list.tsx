"use client"

import { useState } from "react"
import { CopyIcons, CopyText, copyShown, useCopy } from "@/components/copy-button"
import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { machineHref, RecordLink, regionHref, teamHref, userHref } from "@/components/links"
import { Copied, Facts } from "@/components/page"
import { Time } from "@/components/time"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { ListTable } from "@/components/list-table"
import type { Data, Schemas } from "@/lib/api"
import { useCursorList } from "@/lib/paging"

export type AuditEvent = Schemas["OperatorAuditEvent"]
type Target = AuditEvent["target"]

const capital = (text: string) => text.charAt(0).toUpperCase() + text.slice(1)

/** What happened, as a sentence without its subject: "Banned spam@example.net". */
export const sentence = (e: AuditEvent) =>
  capital([e.phrase, e.target.display_name || e.target.name].filter(Boolean).join(" "))

/** Who did it, in words. */
export function actorName({ actor }: AuditEvent): string {
  const who = actor.display_name || actor.email || ""
  if (actor.kind === "system") return "Paperboat"
  if (actor.kind === "directory") return "Directory sync"
  if (actor.kind === "deleted_user") return "Deleted user"
  if (actor.kind === "api_token") return who ? `${who}, API token` : "API token"
  if (actor.kind === "recipe") return who ? `${who}, recipe` : "Recipe"
  if (actor.kind === "agent") return who ? `${who}, AI agent` : "AI agent"
  return who || "Deleted user"
}

/** Why: the words an operator gave, or why it was refused. */
const why = (e: AuditEvent) =>
  e.reason ? (/^[a-z_.]+$/.test(e.reason) ? capital(e.reason.replaceAll(/[._]/g, " ")) : e.reason) : ""

function targetHref(target: Target): string | undefined {
  if (!target.id) return
  if (target.kind === "account" || target.kind === "user" || target.kind === "member") return userHref(target.id)
  if (target.kind === "team") return teamHref(target.id)
  if (target.kind === "machine") return machineHref(target.id)
  if (target.kind === "region") return regionHref(target.id)
}

function TargetName({ target }: { target: Target }) {
  const href = targetHref(target)
  const name = target.display_name || target.name || target.id
  return (
    <>
      {href ? <RecordLink href={href}>{name}</RecordLink> : name}
      {target.display_name && target.name && <span className="text-muted-foreground"> ({target.name})</span>}
    </>
  )
}

/** The audit log, or the part of it that is about one record: a sentence a row, and everything else in the open row. */
export function AuditList({ filters, empty = "Nothing yet." }: { filters: Record<string, string>; empty?: string }) {
  const list = useCursorList<Data<"/v1/admin/audit">>("/v1/admin/audit", filters)
  const [open, setOpen] = useState<AuditEvent>()
  return (
    <>
      <CursorTable
        what="the audit log"
        list={list}
        rows={(d) => d.events}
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
          { header: "Who", className: "hidden w-1/4 sm:table-cell", cell: actorName },
          { header: "When", className: "w-36", cell: (e) => <Time iso={e.occurred_at} relative /> },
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
          <DialogTitle className="wrap-anywhere">{sentence(e)}</DialogTitle>
        </DialogHeader>
        <Facts
          single
          rows={[
            ["Who", actorName(e)],
            Boolean(e.actor.display_name && e.actor.email) && ["Email", e.actor.email],
            ["When", <Time key="t" iso={e.occurred_at} />],
            e.result === "denied" && ["Result", "Refused, nothing changed"],
            e.result === "failed" && ["Result", "Failed. Check whether it changed."],
            why(e) !== "" && ["Reason", why(e)],
            Boolean(e.note) && ["Internal note", e.note],
            Boolean(e.target.id) && ["About", <TargetName key="a" target={e.target} />],
            ...(e.targets ?? []).map((target): [string, React.ReactNode] => [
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
            <tbody className="divide-y divide-divider [&_td]:py-2 [&_td]:pr-3 [&_td]:align-top [&_td]:wrap-anywhere">
              {e.changes?.map((change) => (
                <tr key={change.field}>
                  <td>{fieldName(change.field)}</td>
                  <td className="text-muted-foreground">{value(change.before)}</td>
                  <td>{value(change.after)}</td>
                </tr>
              ))}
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
