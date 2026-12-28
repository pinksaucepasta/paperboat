"use client"

import { CopyText, copyShown } from "@/components/copy-button"
import { ArrowSquareOutIcon, CheckIcon, ProhibitIcon } from "@phosphor-icons/react"
import { useState } from "react"
import { BlockAddressDialog } from "@/components/abuse/block-dialogs"
import { ActionDialog } from "@/components/action-dialog"
import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { TextField } from "@/components/fields"
import { Owner, personName } from "@/components/links"
import { ListToolbar } from "@/components/list-toolbar"
import { Facts } from "@/components/page"
import { copyAction, type DialogControl, type RowAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { DangerButton } from "@/components/danger-button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { operatorAction, useCan, type Data, type Schemas } from "@/lib/api"
import { useCursorList } from "@/lib/paging"
import { useUrlParam, useUrlSearch } from "@/lib/url-state"

type Report = Schemas["AbuseReport"]

const reasons: Record<Report["reason"], string> = {
  phishing: "Phishing",
  malware: "Malware",
  spam: "Spam",
  illegal: "Illegal",
  other: "Other",
}
const states: Record<Report["status"], string> = { open: "Open", actioned: "Blocked", dismissed: "Not abuse" }

/** Opened without telling the page where the visitor came from; it can't reach this window. */
const openSafely = (r: Report) =>
  void window.open(/^https?:\/\//.test(r.url) ? r.url : `https://${r.hostname}`, "_blank", "noopener,noreferrer")

function NotAbuse({ report: r, ...control }: { report: Report } & DialogControl) {
  const [note, setNote] = useState("")
  return (
    <ActionDialog
      {...control}
      title="Close it as not abuse?"
      description={`${r.hostname} stays reachable. You can open the report again.`}
      target={r.id}
      submitLabel="Not abuse"
      pendingLabel="Marking…"
      run={(h) =>
        operatorAction("POST", `/v1/admin/abuse-reports/${encodeURIComponent(r.id)}/triage`, h, {
          status: "dismissed",
          ...(note.trim() && { note: note.trim() }),
        })
      }
    >
      <TextField label="Note" optional value={note} onChange={setNote} maxLength={1000} hint="Only operators see it." />
    </ActionDialog>
  )
}

function actionsFor(r: Report): RowAction[] {
  return [
    { key: "open", label: "Open the page", icon: ArrowSquareOutIcon, onSelect: () => openSafely(r) },
    copyAction("address", r.url || r.hostname),
    ...(r.status === "open"
      ? [
          {
            key: "dismiss",
            label: "Not abuse",
            icon: CheckIcon,
            dialog: (c: DialogControl) => <NotAbuse {...c} report={r} />,
          },
          {
            key: "block",
            label: "Block",
            icon: ProhibitIcon,
            destructive: true,
            dialog: (c: DialogControl) => <BlockAddressDialog {...c} address={r.hostname} report={r.id} />,
          },
        ]
      : [
          {
            key: "reopen",
            label: "Open again",
            dialog: (c: DialogControl) => (
              <ActionDialog
                {...c}
                title="Open the report again?"
                description={r.status === "actioned" ? "The address stays blocked." : undefined}
                target={r.id}
                submitLabel="Open again"
                pendingLabel="Opening again…"
                run={(h) =>
                  operatorAction("POST", `/v1/admin/abuse-reports/${encodeURIComponent(r.id)}/triage`, h, {
                    status: "open",
                  })
                }
              />
            ),
          },
        ]),
  ]
}

/** What people reported about tunnels, the open ones first asked for. */
export function Reports() {
  const people = useCan("people")
  const [typed, setTyped, hostname] = useUrlSearch("q")
  const [status, setStatus] = useUrlParam("status", "open")
  const [reason, setReason] = useUrlParam("reason")
  const [open, setOpen] = useState<Report>()
  const list = useCursorList<Data<"/v1/admin/abuse-reports">>(
    "/v1/admin/abuse-reports",
    { hostname, status: status === "all" ? "" : status, reason },
    { cursor: "cursor", refetchMs: 60_000 },
  )
  return (
    <div className="flex flex-col gap-3">
      <ListToolbar
        search={{ value: typed, onChange: setTyped, placeholder: "Search by address" }}
        filters={[
          {
            key: "status",
            label: "State",
            value: status,
            onChange: (v) => setStatus(v ?? "open"),
            options: { ...states, all: "All" },
            required: true,
          },
          {
            key: "reason",
            label: "Reason",
            value: reason || undefined,
            onChange: (v) => setReason(v ?? ""),
            options: reasons,
          },
        ]}
      />
      <CursorTable
        what="the reports"
        list={list}
        rows={(d) => d.reports}
        rowKey={(r) => r.id}
        empty={hostname || reason ? "No reports match." : status === "open" ? "No open reports." : "No reports."}
        actions={actionsFor}
        columns={[
          { header: "Address", cell: (r) => <Name title={r.hostname} onOpen={() => setOpen(r)} /> },
          { header: "Reason", className: "hidden w-28 sm:table-cell xl:w-[14%]", cell: (r) => reasons[r.reason] },
          {
            header: "Owner",
            className: "hidden w-1/5 md:table-cell xl:w-[28%]",
            cell: (r) => (r.owner ? people ? <Owner person={r.owner} /> : personName(r.owner) : "Nobody"),
          },
          ...(status === "open"
            ? []
            : [
                {
                  header: "State",
                  className: "hidden w-28 sm:table-cell xl:w-[13%]",
                  cell: (r: Report) => states[r.status],
                },
              ]),
          { header: "Reported", className: "w-36 xl:w-[17%]", cell: (r) => <Time iso={r.created_at} relative /> },
        ]}
      />
      {open && <ReportDialog report={open} close={() => setOpen(undefined)} />}
    </div>
  )
}

function ReportDialog({ report: r, close }: { report: Report; close: () => void }) {
  const [next, setNext] = useState<"dismiss" | "block">()
  const control = { open: true, onOpenChange: (open: boolean) => !open && close() }
  if (next === "dismiss") return <NotAbuse {...control} report={r} />
  if (next === "block") return <BlockAddressDialog {...control} address={r.hostname} report={r.id} />
  return (
    <Dialog open onOpenChange={(next) => !next && close()}>
      <DialogContent className="max-h-[90svh] gap-4 overflow-y-auto sm:max-w-lg" data-report={r.id}>
        <DialogHeader>
          <DialogTitle>{r.hostname}</DialogTitle>
        </DialogHeader>
        {r.details && <p className="text-sm wrap-anywhere whitespace-pre-wrap">{r.details}</p>}
        <Facts
          single
          rows={[
            ["Reason", reasons[r.reason]],
            ["Page", <CopyText key="u" value={r.url} title={r.url} className={copyShown} />],
            ["Reported by", r.reporter_email || "Nobody, no email given"],
            ["Reported", <Time key="t" iso={r.created_at} />],
            ["Owner", r.owner ? <Owner key="o" person={r.owner} withEmail /> : "Nobody serves it now"],
            r.status !== "open" && ["Decision", states[r.status]],
            Boolean(r.triaged_by) && ["Decided by", r.triaged_by],
            Boolean(r.triaged_at) && ["Decided", <Time key="d" iso={r.triaged_at!} />],
            Boolean(r.triage_note) && [
              "Note",
              <span key="n" className="wrap-anywhere whitespace-normal" data-sentence>
                {r.triage_note}
              </span>,
              true,
            ],
          ]}
        />
        <DialogFooter>
          <Button variant="outline" size="lg" onClick={() => openSafely(r)}>
            <ArrowSquareOutIcon data-icon="inline-start" />
            Open the page
          </Button>
          {r.status === "open" && (
            <>
              <Button variant="outline" size="lg" onClick={() => setNext("dismiss")}>
                Not abuse
              </Button>
              <DangerButton onClick={() => setNext("block")}>Block</DangerButton>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
