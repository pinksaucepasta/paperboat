"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { AudienceField, audienceReady, type Audience } from "@/components/announcements/audience"
import { useMail, type Announcing } from "@/components/announcements/mail-dialog"
import { BannerPreview, BellPreview } from "@/components/announcements/preview"
import { ChoiceField, LongField, optionsOf, TextField } from "@/components/fields"
import type { DialogControl } from "@/components/row-menu"
import { Checkbox } from "@/components/ui/checkbox"
import { Label } from "@/components/label"
import { operatorAction, useApiQuery, useFeature, type Data, type Schemas } from "@/lib/api"
import { useNow } from "@/lib/use-now"

export type Announcement = Schemas["OperatorAnnouncement"]
type Start = Partial<Pick<Announcement, "title" | "body" | "link_url" | "audience_kind" | "audience_value">>

const places = { notice: "In the bell", banner: "Above every page", mail: "By mail" }

/** A time as `<input type="datetime-local">` shows it, in the viewer's zone. */
const localOf = (iso?: string) =>
  iso ? new Date(Date.parse(iso) - new Date(iso).getTimezoneOffset() * 60_000).toISOString().slice(0, 16) : ""
/** Its value back as a time: "" when empty, undefined when it is none. */
const isoOf = (local: string) =>
  local === "" ? "" : Number.isNaN(Date.parse(local)) ? undefined : new Date(local).toISOString()

/** Tell users something: in the console's bell, above every page, or by mail. `start` fills in a new one. */
export function AnnouncementDialog({ start, ...control }: { start?: Start } & DialogControl) {
  const [place, setPlace] = useState<string>("notice")
  const inConsole = useConsole(place === "banner" ? "banner" : "notice", start)
  const mail = useMail()
  const status = useApiQuery<Data<"/v1/admin/status">>(["server-status"], "/v1/admin/status").data
  // These mails are about our prices, terms and data: only for who sells, and only with a mail server.
  const mails = useFeature("billing") && status?.configuration?.mail_mode === "normal"
  const { fields, ...shown } = place === "mail" ? mail : inConsole
  return (
    <ActionDialog {...control} {...shown} wide title="New announcement">
      <ChoiceField
        label="Where"
        value={place}
        onChange={setPlace}
        options={optionsOf(start || !mails ? { notice: places.notice, banner: places.banner } : places)}
      />
      {fields}
    </ActionDialog>
  )
}

export function EditDialog({ existing, ...control }: { existing: Announcement } & DialogControl) {
  const { fields, ...shown } = useConsole(existing.kind, existing, existing)
  return (
    <ActionDialog
      {...control}
      {...shown}
      wide
      title="Change the announcement"
      description="Users see the change at once."
    >
      {fields}
    </ActionDialog>
  )
}

/** The fields of an announcement in the console, and what they send. */
function useConsole(kind: Announcement["kind"], start?: Start, existing?: Announcement): Announcing {
  const sells = useFeature("billing")
  const [title, setTitle] = useState(start?.title ?? "")
  const [body, setBody] = useState(start?.body ?? "")
  const [link, setLink] = useState(start?.link_url ?? "")
  const [severity, setSeverity] = useState<string>(existing?.severity ?? "info")
  const [dismissible, setDismissible] = useState(existing?.dismissible ?? true)
  const [audience, setAudience] = useState<Audience>({
    kind: start?.audience_kind ?? "all",
    value: start?.audience_value ?? "",
  })
  const [starts, setStarts] = useState(localOf(existing?.starts_at))
  const [ends, setEnds] = useState(localOf(existing?.ends_at))
  const now = useNow()
  const from = isoOf(starts)
  const until = isoOf(ends)
  const timesOk =
    from !== undefined && until !== undefined && (until === "" || Date.parse(until) > (from ? Date.parse(from) : now))
  const linkOk = /^(https:\/\/\S+|\/(?!\/)[^\s\\]*)?$/.test(link.trim())
  const shown = { title: title.trim(), body: body.trim(), link: link.trim() }
  const input = {
    kind,
    title: shown.title,
    body: shown.body,
    link_url: shown.link,
    severity,
    dismissible,
    audience_kind: audience.kind,
    audience_value: audience.value,
    ...(from && { starts_at: from }),
    ...(until && { ends_at: until }),
  }
  return {
    target: existing?.id ?? "announcements",
    submitLabel: existing ? "Save" : from && Date.parse(from) > now ? "Schedule" : "Show it",
    pendingLabel: existing ? "Saving…" : from && Date.parse(from) > now ? "Scheduling…" : "Showing it…",
    valid: shown.title !== "" && linkOk && timesOk && audienceReady(audience),
    run: (h) =>
      existing
        ? operatorAction("PUT", `/v1/admin/announcements/${encodeURIComponent(existing.id)}`, h, input)
        : operatorAction("POST", "/v1/admin/announcements", h, input),
    fields: (
      <>
        <AudienceField audience={audience} onChange={setAudience} />
        <TextField label="Title" value={title} onChange={setTitle} maxLength={80} />
        <LongField label="Text" optional value={body} onChange={setBody} maxLength={280} rows={3} />
        <TextField
          label="Link"
          optional
          value={link}
          onChange={setLink}
          maxLength={512}
          placeholder={sells ? "https://example.com or /billing" : "https://example.com"}
          wrong={!linkOk}
          hint={
            linkOk ? undefined : `Use an https address or a page of the console${sells ? ", such as /billing" : ""}.`
          }
        />
        {kind === "banner" && (
          <>
            <ChoiceField
              label="How it looks"
              value={severity}
              onChange={setSeverity}
              options={optionsOf({ info: "Information", warning: "Warning", critical: "Urgent" })}
            />
            <Label className="flex items-center gap-2 text-sm">
              <Checkbox checked={dismissible} onCheckedChange={(v) => setDismissible(v === true)} />
              Users can close it
            </Label>
          </>
        )}
        <div className="grid gap-4 sm:grid-cols-2">
          <TextField
            label="From"
            optional
            type="datetime-local"
            value={starts}
            onChange={setStarts}
            hint="Empty starts now."
          />
          <TextField
            label="Until"
            optional
            type="datetime-local"
            value={ends}
            onChange={setEnds}
            wrong={!timesOk}
            hint={timesOk ? "Empty keeps it until you take it back." : "It must end after it starts."}
          />
        </div>
        <div className="flex flex-col gap-1.5 text-sm">
          <span className="text-xs font-medium">What they see</span>
          {kind === "banner" ? (
            <BannerPreview {...shown} severity={severity} dismissible={dismissible} />
          ) : (
            <BellPreview {...shown} />
          )}
        </div>
      </>
    ),
  }
}
