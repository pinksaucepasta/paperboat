"use client"

import { useEffect, useState } from "react"
import type { Capture } from "@/lib/inspector/feed"
import { isSigned, isStale, requestBytes, schemeNames, unsignable, type Scheme } from "@/lib/inspector/signature"
import { Fold } from "@/components/tunnels/inspector-body"
import { Input } from "@/components/input"
import { Field, FieldLabel } from "@/components/ui/field"

/** The webhook secrets typed on this page, by provider: React state only, gone with the page. */
export type Secrets = Partial<Record<Scheme, string>>

/** Where a secret is typed. It isn't part of a form, so no browser offers to keep it. */
export function SecretField({
  scheme,
  secrets,
  onChange,
}: {
  scheme: Scheme
  secrets: Secrets
  onChange: (secrets: Secrets) => void
}) {
  return (
    <Field className="gap-1.5">
      <FieldLabel htmlFor={`secret-${scheme}`}>{schemeNames[scheme]} signing secret</FieldLabel>
      <Input
        id={`secret-${scheme}`}
        type="password"
        autoComplete="off"
        data-1p-ignore
        data-lpignore="true"
        spellCheck={false}
        value={secrets[scheme] ?? ""}
        onChange={(event) => onChange({ ...secrets, [scheme]: event.target.value.trim() })}
      />
      <p className="text-xs text-muted-foreground">Stays in this tab until you leave the page. Never saved or sent.</p>
    </Field>
  )
}

type Verdict = { word: string; tone?: string; more?: string }

/** Whether a webhook was signed with the person's secret, worked out in this browser. */
export function Signature({
  record,
  scheme,
  secrets,
  onSecrets,
}: {
  record: Capture
  scheme: Scheme
  secrets: Secrets
  onSecrets: (secrets: Secrets) => void
}) {
  const secret = secrets[scheme] ?? ""
  const impossible = unsignable(record)
  const [checked, setChecked] = useState<{ record: Capture; secret: string; verdict: Verdict }>()
  useEffect(() => {
    if (!secret || impossible) return
    let left = false
    const say = (verdict: Verdict) => !left && setChecked({ record, secret, verdict })
    isSigned(scheme, record.request_headers, requestBytes(record), secret).then(
      (valid) =>
        say(
          !valid
            ? { word: "not valid", tone: "text-destructive", more: "Another secret signed it, or it was changed." }
            : isStale(scheme, record.request_headers, Date.parse(record.started_at))
              ? {
                  word: "valid, but old",
                  tone: "text-warning",
                  more: "It was signed more than 5 minutes before it arrived, so most services refuse it.",
                }
              : { word: "valid", tone: "text-success" },
        ),
      (error: unknown) =>
        say({ word: "not checked", more: error instanceof Error ? error.message : "This browser can’t check it." }),
    )
    return () => {
      left = true
    }
  }, [record, scheme, secret, impossible])
  const verdict: Verdict =
    !impossible && checked?.record === record && checked.secret === secret && secret
      ? checked.verdict
      : { word: "not checked", more: impossible }
  return (
    <Fold
      title="Signature"
      detail={
        <span role="status">
          {schemeNames[scheme]}, <span className={verdict.tone}>{verdict.word}</span>
        </span>
      }
    >
      <div className="flex flex-col gap-2">
        {verdict.more && <p className="text-sm">{verdict.more}</p>}
        {!impossible && <SecretField scheme={scheme} secrets={secrets} onChange={onSecrets} />}
      </div>
    </Fold>
  )
}
