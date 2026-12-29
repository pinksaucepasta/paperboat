"use client"

import { PlusIcon } from "@phosphor-icons/react"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { AnnouncementDialog, EditDialog, type Announcement } from "@/components/announcements/announcement-dialog"
import { AudienceName } from "@/components/announcements/audience"
import { mailKinds, type Mail } from "@/components/announcements/mail-dialog"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { ListToolbar } from "@/components/list-toolbar"
import { Page } from "@/components/page"
import type { RowAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { operatorAction, useFeature } from "@/lib/api"
import { formatCount } from "@/lib/format"
import { useAllPages } from "@/lib/paging"
import { useUrlParam } from "@/lib/url-state"

type Row = {
  key: string
  at: string
  title: string
  below?: string
  place: "notice" | "banner" | "mail"
  state: string
  audience: { kind: string; value: string }
  reached: string
  item?: Announcement
  until?: string
}

const places = { notice: "Bell", banner: "Banner", mail: "Mail" }
const states: Record<string, string> = {
  scheduled: "Starts later",
  live: "Shown now",
  ended: "Ended",
  retracted: "Taken back",
  sent: "Sent",
}

const ofConsole = (a: Announcement): Row => ({
  key: a.id,
  at: a.starts_at,
  title: a.title,
  below: a.body || undefined,
  place: a.kind,
  state: a.state,
  audience: { kind: a.audience_kind, value: a.audience_value ?? "" },
  reached: a.kind === "banner" ? `${formatCount(a.dismissals)} closed it` : `${formatCount(a.reads)} read it`,
  item: a,
  until: a.ends_at,
})
const ofMail = (m: Mail): Row => ({
  key: m.id ?? m.subject,
  at: m.created_at ?? "",
  title: m.subject,
  below: `${mailKinds[m.kind] ?? "Notice"}${m.late ? ", sent late" : ""}`,
  place: "mail",
  state: "sent",
  audience: { kind: m.audience_kind, value: m.audience_value ?? "" },
  reached: `${formatCount(m.recipients)} sent`,
})

const actionsFor = ({ item }: Row): RowAction[] =>
  !item || item.state === "retracted" || item.state === "ended"
    ? []
    : [
        { key: "edit", label: "Change", dialog: (c) => <EditDialog {...c} existing={item} /> },
        {
          key: "retract",
          label: "Take back",
          destructive: true,
          dialog: (c) => (
            <ActionDialog
              {...c}
              title={`Take back “${item.title}”?`}
              description="It disappears for everyone at once and can’t be shown again."
              target={item.id}
              destructive
              submitLabel="Take back"
              pendingLabel="Taking back…"
              run={(h) =>
                operatorAction("POST", `/v1/admin/announcements/${encodeURIComponent(item.id)}/retract`, h, {})
              }
            />
          ),
        },
      ]

/** What we told users, wherever they saw it: one list of the console's bell, its banners and our mails. */
export default function AnnouncementsPage() {
  const sells = useFeature("billing")
  const [place, setPlace] = useUrlParam("where")
  const [state, setState] = useUrlParam("state")
  const [adding, setAdding] = useState(false)
  const shown = useAllPages<Announcement>("/v1/admin/announcements", 60_000)
  const mails = useAllPages<Mail>(sells ? "/v1/admin/notices" : null, 60_000)
  const failed = [shown, ...(sells ? [mails] : [])].find((q) => q.isError && !q.data)
  const rows =
    shown.data && (!sells || mails.data)
      ? [...shown.data.map(ofConsole), ...(sells && mails.data ? mails.data.map(ofMail) : [])]
          .filter((r) => (!place || r.place === place) && (!state || r.state === state))
          .sort((a, b) => b.at.localeCompare(a.at))
      : undefined
  return (
    <Page title="Announcements">
      <div className="flex flex-col gap-3">
        <ListToolbar
          filters={[
            {
              key: "where",
              label: "Where",
              value: place || undefined,
              onChange: (v) => setPlace(v ?? ""),
              options: sells ? places : { notice: places.notice, banner: places.banner },
            },
            {
              key: "state",
              label: "State",
              value: state || undefined,
              onChange: (v) => setState(v ?? ""),
              options: sells ? states : Object.fromEntries(Object.entries(states).filter(([key]) => key !== "sent")),
            },
          ]}
        >
          <Button size="lg" onClick={() => setAdding(true)}>
            <PlusIcon data-icon="inline-start" />
            New announcement
          </Button>
        </ListToolbar>
        {failed ? (
          <ErrorBlock what="the announcements" error={failed.error!} retry={() => failed.refetch()} />
        ) : (
          <Table
            items={rows}
            rowKey={(r) => r.key}
            empty={place || state ? "No announcements match." : "Nothing announced yet."}
            actions={actionsFor}
            columns={[
              { header: "Announcement", cell: (r) => <Name title={r.title} /> },
              { header: "Text", className: "hidden w-40 2xl:table-cell", cell: (r) => r.below },
              { header: "Where", className: "hidden w-20 sm:table-cell", cell: (r) => places[r.place] },
              {
                header: "Who gets it",
                className: "hidden w-32 md:table-cell",
                cell: (r) => <AudienceName {...r.audience} />,
              },
              { header: "Reached", className: "hidden w-32 lg:table-cell", cell: (r) => r.reached },
              {
                header: "State",
                className: "w-32 sm:w-52",
                cell: (r) => (
                  <>
                    <span className={r.state === "live" ? "text-foreground" : undefined}>{states[r.state]}</span>
                    {r.state === "live" && r.until && (
                      <span className="ml-2 text-xs max-sm:hidden">
                        until <Time iso={r.until} relative />
                      </span>
                    )}
                  </>
                ),
              },
              { header: "When", className: "hidden w-28 sm:table-cell", cell: (r) => <Time iso={r.at} relative /> },
            ]}
          />
        )}
      </div>
      {adding && <AnnouncementDialog open onOpenChange={setAdding} />}
    </Page>
  )
}
