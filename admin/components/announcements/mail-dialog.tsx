"use client"

import { useQuery } from "@tanstack/react-query"
import { useState } from "react"
import type { ActionDialogProps } from "@/components/action-dialog"
import { AudienceField, audienceReady, type Audience } from "@/components/announcements/audience"
import { ChoiceField, LongField, optionsOf, TextField } from "@/components/fields"
import { Skeleton } from "@/components/ui/skeleton"
import { useDebounced } from "@/hooks/use-debounced"
import { operatorAction, type ApiError, type Schemas } from "@/lib/api"
import { idempotencyKey } from "@/lib/request"
import { count } from "@/lib/format"

/** What the announcement dialog shows and does for one place. */
export type Announcing = Pick<
  ActionDialogProps<unknown>,
  "target" | "submitLabel" | "pendingLabel" | "valid" | "run"
> & {
  fields: React.ReactNode
}

export type Mail = Schemas["OperatorNotice"]

export const mailKinds: Record<string, string> = {
  price_increase: "Higher price",
  terms_change: "New terms",
  subprocessor: "New subprocessor",
  breach: "Data breach",
}

type Field = {
  key: string
  label: string
  long?: boolean
  optional?: boolean
  type?: string
  placeholder?: string
  hint?: string
}

const effective: Field = { key: "effective", label: "From", type: "date", hint: "At least 30 days from today." }
const changes: Field = { key: "detail", label: "What changes", long: true }
const more: Field = { key: "link", label: "More information", optional: true, placeholder: "https://example.com" }
const contact: Field = { key: "contact", label: "Who to write to", placeholder: "privacy@example.com" }
/** What each mail needs to say, as our terms promise it. */
const fields: Record<string, Field[]> = {
  price_increase: [effective, changes, more],
  terms_change: [
    effective,
    changes,
    { ...more, label: "Link to the new text", optional: false },
    {
      key: "urgent_reason",
      label: "Why sooner than 30 days",
      optional: true,
      hint: "Only for the law or a security problem.",
    },
  ],
  subprocessor: [
    effective,
    { key: "name", label: "Company" },
    { key: "purpose", label: "What it does for us", placeholder: "send mail" },
    { key: "location", label: "Where", placeholder: "the United States" },
    contact,
    more,
  ],
  breach: [
    {
      key: "aware_at",
      label: "When we learned of it",
      type: "datetime-local",
      hint: "Customers must hear within 48 hours of this.",
    },
    { key: "what", label: "What happened", long: true },
    { key: "data", label: "Which data", long: true },
    { key: "actions", label: "What we do about it", long: true },
    contact,
    more,
  ],
}

/** A mail to customers. The server writes it and counts who gets it on every pause in typing, so what is shown is what is sent. */
export function useMail(): Announcing {
  const [kind, setKind] = useState("price_increase")
  const [audience, setAudience] = useState<Audience>({ kind: "paid", value: "" })
  const [text, setText] = useState<Record<string, string>>({})
  const said = Object.fromEntries(
    fields[kind].map(({ key }) => [key, (text[key] ?? "").trim()]).filter(([, value]) => value),
  )
  if (said.aware_at)
    said.aware_at = Number.isNaN(Date.parse(said.aware_at)) ? "" : new Date(said.aware_at).toISOString()
  const complete = audienceReady(audience) && fields[kind].every((f) => f.optional || said[f.key])
  const input = JSON.stringify({ kind, audience_kind: audience.kind, audience_value: audience.value, ...said })
  const settled = useDebounced(input, 600)
  const preview = useQuery<Mail, ApiError>({
    queryKey: ["mail-preview", settled],
    enabled: complete && settled === input,
    retry: false,
    queryFn: () =>
      operatorAction<Mail>(
        "POST",
        "/v1/admin/notices",
        { target: "notices", key: idempotencyKey() },
        { ...(JSON.parse(settled) as object), dry_run: true },
      ),
  })
  const mail = complete && settled === input ? preview.data : undefined
  return {
    target: "notices",
    submitLabel: mail ? `Send to ${count(mail.recipients, "person", "people")}` : "Send",
    pendingLabel: "Sending…",
    valid: mail !== undefined && mail.recipients > 0,
    run: (h) => operatorAction("POST", "/v1/admin/notices", h, JSON.parse(input) as object),
    fields: (
      <>
        <ChoiceField label="About" value={kind} onChange={setKind} options={optionsOf(mailKinds)} />
        <AudienceField audience={audience} onChange={setAudience} paid />
        {fields[kind].map(({ key, long, ...field }) =>
          long ? (
            <LongField
              key={key}
              {...field}
              value={text[key] ?? ""}
              onChange={(value) => setText({ ...text, [key]: value })}
              maxLength={1000}
              rows={3}
            />
          ) : (
            <TextField
              key={key}
              {...field}
              value={text[key] ?? ""}
              onChange={(value) => setText({ ...text, [key]: value })}
            />
          ),
        )}
        <div className="flex flex-col gap-1.5 text-sm" data-mail-preview>
          <span className="font-medium">What they get</span>
          {!complete ? (
            <p className="text-muted-foreground">Fill in the fields to see the mail.</p>
          ) : mail ? (
            <>
              <span>{mail.subject}</span>
              <iframe title="The mail" sandbox="" srcDoc={mail.html} className="h-64 w-full rounded-lg bg-white" />
              <span className="text-xs text-muted-foreground">
                {mail.recipients === 0 ? "Nobody matches, so nothing would be sent." : "A mail can’t be taken back."}
              </span>
              {mail.late && (
                <span className="text-xs text-destructive">
                  More than 48 hours have passed. Send it now; it is recorded as late.
                </span>
              )}
            </>
          ) : preview.isError ? (
            <p role="alert" className="text-destructive">
              {preview.error.message}
            </p>
          ) : (
            <Skeleton className="h-64 w-full" />
          )}
        </div>
      </>
    ),
  }
}
