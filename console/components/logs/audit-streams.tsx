"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { ApiError, useApiQuery } from "@/lib/api"
import {
  auditStreamsQuery,
  removeAuditStream,
  saveAuditStream,
  testAuditStream,
  type AuditStream,
  type AuditStreamInput,
  type StreamKind,
} from "@/lib/audit-streams"
import { sameHost } from "@/lib/same-host"
import { useTimeFormat } from "@/lib/use-time-format"
import { TextField } from "@/components/fields"
import { OneTimeSecret } from "@/components/one-time-secret"
import { S3Fields } from "@/components/s3-fields"
import { ConfirmAction } from "@/components/list-toolbar"
import { Row, Section, SettingRow } from "@/components/section"
import { Button } from "@/components/button"
import { DangerButton } from "@/components/danger-button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Switch } from "@/components/switch"
import { TextSkeleton } from "@/components/skeletons"
import { useCount } from "@/lib/last-count"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/*
 * Logs → Streaming: the team's audit log (and, per destination, its network flow logs) sent to a SIEM as it happens, at most one HTTPS and
 * one S3-compatible destination (server/docs/teams-business.md "Streaming to a SIEM"). Owners and
 * admins set them up; auditors see their status.
 */

const kinds: Record<StreamKind, { title: string; about: string }> = {
  https: {
    title: "HTTPS",
    about:
      "Batches of events as NDJSON, POSTed to your SIEM (Splunk HEC, Datadog, Axiom, Elastic…), signed with a secret.",
  },
  s3: {
    title: "S3-compatible storage",
    about: "One gzip NDJSON file per batch in your bucket (AWS S3, Cloudflare R2, Backblaze B2, MinIO).",
  },
}

export function AuditStreams({ team, canConfigure }: { team: string; canConfigure: boolean }) {
  const streams = useApiQuery(auditStreamsQuery(team))
  // Without the plan the page is one line, also while it loads.
  const offered = useCount("streams", streams.isPending ? undefined : Number(!streams.isError), 1) > 0
  if (streams.isError) {
    const plan = streams.error instanceof ApiError && streams.error.code === "team_plan_required"
    return (
      <p className="py-6 text-sm text-muted-foreground">
        {plan ? "Streaming the audit log is part of the Team plan." : <ErrorMessage error={streams.error} />}
      </p>
    )
  }
  if (!offered)
    return (
      <div className="py-6">
        <TextSkeleton className="w-80" />
      </div>
    )
  return (
    <div className="flex flex-col gap-10">
      <p className="max-w-2xl text-sm text-muted-foreground">Events arrive within about a minute, in order.</p>
      {(["https", "s3"] as const).map((kind) => (
        <Destination
          key={kind}
          team={team}
          kind={kind}
          loading={!streams.data}
          stream={streams.data?.find((stream) => stream.kind === kind)}
          canConfigure={canConfigure}
        />
      ))}
    </div>
  )
}

function Destination({
  team,
  kind,
  loading,
  stream,
  canConfigure,
}: {
  team: string
  kind: StreamKind
  loading: boolean
  stream?: AuditStream
  canConfigure: boolean
}) {
  const time = useTimeFormat()
  // 0 without one; else 1, 2 more when something waits, 4 more after an error.
  const last = useCount(
    `stream-${kind}`,
    loading ? undefined : stream ? 1 + (stream.pending > 0 ? 2 : 0) + (stream.last_error ? 4 : 0) : 0,
  )
  const has = last > 0
  const value = <TextSkeleton className="w-40" />
  const queryClient = useQueryClient()
  const [editing, setEditing] = useShellState(`logs/audit-streams.tsx:editing:${kind}`, false)
  const [removing, setRemoving] = useState(false)
  const test = useMutation({
    mutationFn: () => testAuditStream(team, kind),
    onSettled: () => queryClient.invalidateQueries({ queryKey: auditStreamsQuery(team).queryKey }),
  })
  const flows = useMutation({
    mutationFn: (include: boolean) => saveAuditStream(team, kind, { ...storedInput(stream!), include_flows: include }),
    onSettled: () => queryClient.invalidateQueries({ queryKey: auditStreamsQuery(team).queryKey }),
  })
  return (
    <Section
      title={kinds[kind].title}
      info={{ title: kinds[kind].title, body: kinds[kind].about }}
      action={
        canConfigure && (
          <span className="flex gap-2">
            {has && (
              <Button variant="outline" disabled={loading || test.isPending} onClick={() => test.mutate()}>
                {test.isPending ? "Sending…" : "Send test event"}
              </Button>
            )}
            <Button variant={has ? "outline" : "default"} disabled={loading} onClick={() => setEditing(true)}>
              {has ? "Edit" : "Set up"}
            </Button>
          </span>
        )
      }
    >
      {!has ? (
        <p className="py-3 text-sm text-muted-foreground">Not set up.</p>
      ) : (
        <>
          <Row label={kind === "s3" ? "Bucket" : "Endpoint"}>
            {!stream ? (
              value
            ) : (
              <span className="font-mono text-code">
                {kind === "s3" ? `${stream.bucket}/${stream.prefix ?? ""}` : stream.url}
              </span>
            )}
          </Row>
          <Row label="Status">
            {!stream ? (
              value
            ) : stream.failing_since ? (
              <span className="text-destructive">Failing since {time.dateTime(stream.failing_since)}</span>
            ) : stream.last_delivered_at ? (
              `Delivered ${time.relative(stream.last_delivered_at)}`
            ) : (
              "Waiting for the first event"
            )}
          </Row>
          {(last & 2) > 0 && <Row label="Waiting to be sent">{stream ? `${stream.pending} events` : value}</Row>}
          <SettingRow
            label="Include network flows"
            htmlFor={`stream-${kind}-flows`}
            description={
              flows.isError ? (
                <span className="text-destructive">
                  <ErrorMessage error={flows.error} />
                </span>
              ) : undefined
            }
          >
            <Switch
              id={`stream-${kind}-flows`}
              data-stream-flows={kind}
              checked={flows.isPending ? flows.variables : (stream?.include_flows ?? false)}
              disabled={!canConfigure || loading || flows.isPending}
              onCheckedChange={(checked) => flows.mutate(checked)}
            />
          </SettingRow>
          {(last & 4) > 0 && (
            <div className="border-b border-divider py-3 text-sm text-destructive">
              {stream ? `Last error: ${stream.last_error}` : value}
            </div>
          )}
          {test.isSuccess && <p className="py-2 text-sm text-muted-foreground">Test event delivered.</p>}
          {test.isError && (
            <p className="py-2 text-sm text-destructive">
              <ErrorMessage error={test.error} />
            </p>
          )}
          {canConfigure && (
            <DangerButton className="mt-2 self-start" disabled={loading} onClick={() => setRemoving(true)}>
              Stop streaming
            </DangerButton>
          )}
        </>
      )}
      <StreamDialog team={team} kind={kind} stream={stream} open={editing} onOpenChange={setEditing} />
      <ConfirmAction
        open={removing}
        onOpenChange={setRemoving}
        title={`Stop streaming to ${kinds[kind].title}?`}
        description="Events stop being sent to this destination. The audit log itself is kept."
        action="Stop streaming"
        pending="Stopping…"
        mutation={{
          mutationFn: () => removeAuditStream(team, kind),
          onSuccess: () => queryClient.invalidateQueries({ queryKey: auditStreamsQuery(team).queryKey }),
        }}
      />
    </Section>
  )
}

/** The stored settings as a PUT body: empty secrets keep the stored ones, so saving them changes nothing else. */
const storedInput = (stream: AuditStream): AuditStreamInput =>
  stream.kind === "https"
    ? { url: stream.url, header_name: stream.header_name ?? "", include_flows: stream.include_flows }
    : {
        url: stream.url,
        region: stream.region ?? "",
        bucket: stream.bucket ?? "",
        prefix: stream.prefix ?? "",
        access_key_id: stream.access_key_id ?? "",
        include_flows: stream.include_flows,
      }

type Draft = Required<Omit<AuditStreamInput, "include_flows">>

function StreamDialog({
  team,
  kind,
  stream,
  open,
  onOpenChange,
}: {
  team: string
  kind: StreamKind
  stream?: AuditStream
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const queryClient = useQueryClient()
  const blank: Draft = {
    url: stream?.url ?? "",
    header_name: stream?.header_name ?? "",
    header_value: "",
    region: stream?.region ?? "",
    bucket: stream?.bucket ?? "",
    prefix: stream?.prefix ?? "",
    access_key_id: stream?.access_key_id ?? "",
    secret_access_key: "",
  }
  const [draft, setDraft] = useShellState("logs/audit-streams.tsx:draft", blank)
  const [secret, setSecret] = useState<string>()
  // The server uses a stored secret only at the host it was saved for.
  const keepsSecret = stream !== undefined && sameHost(stream.url, draft.url)
  const keepsHeader = keepsSecret && Boolean(stream.header_name) && draft.header_name.trim() === stream.header_name
  const save = useMutation({
    mutationFn: () => {
      // PUT replaces the stream: send the stored flow setting back (the switch owns it), so a save never turns it off.
      const include_flows = stream?.include_flows ?? false
      const input: AuditStreamInput =
        kind === "https"
          ? {
              include_flows,
              url: draft.url.trim(),
              // An empty name clears the header; an empty value keeps the stored one (PUT semantics).
              header_name: draft.header_name.trim(),
              ...(draft.header_value && { header_value: draft.header_value }),
            }
          : {
              include_flows,
              url: draft.url.trim(),
              region: draft.region.trim(),
              bucket: draft.bucket.trim(),
              prefix: draft.prefix.trim(),
              access_key_id: draft.access_key_id.trim(),
              ...(draft.secret_access_key && { secret_access_key: draft.secret_access_key }),
            }
      return saveAuditStream(team, kind, input)
    },
    onSuccess: async (saved) => {
      await queryClient.invalidateQueries({ queryKey: auditStreamsQuery(team).queryKey })
      // The signing secret is returned once, when an HTTPS stream is created.
      if (saved.signing_secret) setSecret(saved.signing_secret)
      else onOpenChange(false)
    },
  })
  const field = (
    name: "url" | "header_name" | "header_value",
    label: string,
    props: Partial<React.ComponentProps<typeof TextField>> = {},
  ) => (
    <TextField
      id={`stream-${name}`}
      label={label}
      value={draft[name]}
      onChange={(value) => setDraft({ ...draft, [name]: value })}
      autoComplete="off"
      spellCheck={false}
      {...props}
    />
  )
  const close = (next: boolean) => {
    if (!next) {
      setSecret(undefined)
      setDraft(blank)
      save.reset()
    }
    onOpenChange(next)
  }

  return (
    // The signing secret is shown once: while it is up, or on its way, only its Done closes.
    <Dialog open={open} onOpenChange={(next) => (next || (!secret && !save.isPending)) && close(next)}>
      <DialogContent className="gap-4 sm:max-w-lg" showCloseButton={!secret}>
        <DialogHeader>
          <DialogTitle>
            {secret ? "Signing secret" : `${stream ? "Edit" : "Set up"} ${kinds[kind].title} streaming`}
          </DialogTitle>
        </DialogHeader>
        {secret ? (
          <>
            <p className="text-sm text-muted-foreground">
              Use this secret to check that log entries really come from Paperboat.
            </p>
            <OneTimeSecret secrets={[{ value: secret, copyLabel: "Copy secret" }]} onDone={() => close(false)} />
          </>
        ) : (
          <form
            className="flex flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              save.mutate()
            }}
          >
            {kind === "https" ? (
              <>
                {field("url", "Endpoint", {
                  type: "url",
                  required: true,
                  placeholder: "https://siem.example.com/ingest",
                })}
                {field("header_name", "Header name", { optional: true, placeholder: "Authorization" })}
                {draft.header_name.trim() &&
                  // A header that is already stored keeps its value unless a new one is entered.
                  field("header_value", "Header value", {
                    type: "password",
                    required: !keepsHeader,
                    placeholder: keepsHeader ? "Unchanged" : undefined,
                  })}
              </>
            ) : (
              <S3Fields
                id="stream"
                value={{ ...draft, endpoint: draft.url }}
                onChange={(name, value) => setDraft({ ...draft, [name === "endpoint" ? "url" : name]: value })}
                keepsSecret={keepsSecret}
                lowercaseRegion
              >
                <p className="text-xs text-muted-foreground">
                  The key only needs permission to put objects in the folder.
                </p>
              </S3Fields>
            )}
            {save.isError && (
              <p className="text-sm text-destructive">
                <ErrorMessage error={save.error} />
              </p>
            )}
            <DialogFooter>
              <Button type="button" size="lg" variant="outline" disabled={save.isPending} onClick={() => close(false)}>
                Cancel
              </Button>
              <Button type="submit" size="lg" disabled={save.isPending}>
                {save.isPending ? (stream ? "Saving…" : "Starting…") : stream ? "Save" : "Start streaming"}
              </Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}
