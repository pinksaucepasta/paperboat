"use client"

import { SentenceSkeleton, TextSkeleton } from "@/components/skeletons"
import { useCount } from "@/lib/last-count"
import { KeptLines, KeptPart, useKeptRows } from "@/components/kept"
import { CheckCircleIcon, CircleIcon, CircleNotchIcon, WarningCircleIcon } from "@phosphor-icons/react"
import { useQueryClient, type QueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { LongField, TextField } from "@/components/fields"
import { machineHref, RecordLink } from "@/components/links"
import { Panel } from "@/components/page"
import { DangerRow, DangerZone } from "@/components/section"
import { CodeField, isCode } from "@/components/code-field"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { DangerButton } from "@/components/danger-button"
import { Checkbox } from "@/components/ui/checkbox"
import { Skeleton } from "@/components/ui/skeleton"
import { Label } from "@/components/label"
import { ApiError, operatorAction, useApiQuery, useFeature, type Schemas } from "@/lib/api"
import { sentence } from "@/lib/customers"
import { count, formatCount, formatPlatform } from "@/lib/format"
import { isVersion } from "@/lib/releases"
import { cn } from "@/lib/utils"

type Preview = Schemas["BreakGlassPreview"]
type Run = Schemas["BreakGlassRun"]
type StepName = Run["stages"][number]["name"]

/** The words the server wants typed. */
const phrase = "BREAK GLASS"

/** The new keys the server needs first, and how each gets there; the names are the server's checks (internal/breakglass). */
const keys: Record<string, { title: string; step: React.ReactNode }> = {
  "mint signing keys": {
    title: "Key that signs machine credentials",
    step: (
      <>
        Add a new key to <code>PAPERBOAT_MINT_SIGNING_KEYS</code> beside the old one, name it in{" "}
        <code>PAPERBOAT_MINT_ACTIVE_KEY_ID</code>, deploy.
      </>
    ),
  },
  "session keys": {
    title: "Key for sign-ins",
    step: (
      <>
        Put a new key first in <code>PAPERBOAT_SESSION_KEYS</code>, keep the old one behind it, deploy.
      </>
    ),
  },
  "encryption key ring": {
    title: "Key for stored secrets",
    step: (
      <>
        Set <code>PAPERBOAT_ENCRYPTION_KEY</code> to the new key, a comma and the old one, deploy.
      </>
    ),
  },
}

const steps: Record<StepName, { title: string; detail: string }> = {
  publish: { title: "Hand out the new keys", detail: "Machines trust the old and the new ones." },
  pickup: { title: "Wait for the machines", detail: "Until those online have the new keys, at most 20 minutes." },
  switch: { title: "Use the new keys", detail: "The old ones no longer sign anything." },
  revoke: { title: "Sign everyone out", detail: "Browsers, pb, API tokens and other operators; you stay signed in." },
  reseal: { title: "Lock stored secrets with the new key", detail: "Nothing changes for users." },
  floor: { title: "Refuse old versions of pb", detail: "Only when you asked for it." },
  retire: {
    title: "Throw the old keys away",
    detail: "The last one goes about an hour after the start, when every machine has renewed.",
  },
}

const sum = (counts: Record<string, number>) => Object.values(counts).reduce((a, b) => a + b, 0)

/** Replacing every key after a break-in. Only the part one is in is shown: before, start, running, after. */
export function Emergency() {
  const latest = useApiQuery<Run>(["emergency", "latest"], "/v1/admin/breakglass/runs/latest", (run) =>
    run?.state === "running" ? 2000 : 60_000,
  )
  const run = latest.data
  const [closed, setClosed] = useStored("emergency-closed")
  // Which part it was in the last time: it loads as that one.
  const part = !run ? 0 : run.state === "running" ? 1 : run.state === "done" && closed !== run.id ? 2 : 0
  const last = useCount("part", latest.isPending ? undefined : part)
  const doing = run?.stages.filter((s) => s.state !== "skipped")
  const stepCount = useCount("steps", doing?.length, 7)
  const at = useCount(
    "step",
    doing?.findIndex((s) => s.state === "running"),
  )
  const things = useCount("things", run && run.preview.third_party_checklist.length + 3, 7)
  const [, heightOf] = useKeptRows("things", false)
  if (latest.isPending && last > 0)
    return (
      <>
        <Panel
          title={last === 1 ? "Replacing the keys" : "The keys are replaced"}
          action={
            last === 1 ? (
              <DangerButton disabled>Stop</DangerButton>
            ) : (
              <Button size="lg" variant="outline" disabled>
                Finish
              </Button>
            )
          }
        >
          <KeptLines name="intro" />
          <LoadingRows
            heightOf={last === 2 ? heightOf : undefined}
            rows={
              last === 1
                ? (Object.keys(steps) as StepName[])
                    .filter((name) => stepCount > 6 || name !== "floor")
                    .map((name, n) => [steps[name].title, n === at && steps[name].detail])
                : Array.from({ length: things }, (_, n) =>
                    n === 0
                      ? ["Take the old keys off the server", afterOldKeys]
                      : n === things - 2
                        ? ["Tell the data protection authority", afterAuthority]
                        : n === things - 1
                          ? ["Tell customers", <SentenceSkeleton key="c">Within 48 hours, by mail.</SentenceSkeleton>]
                          : [
                              <TextSkeleton key="t" className="w-40" />,
                              <SentenceSkeleton key="d">
                                API key and webhook signing secret. Stripe dashboard, Developers.
                              </SentenceSkeleton>,
                            ],
                  )
            }
          />
        </Panel>
        {last === 1 && <KeptPart name="missing" />}
      </>
    )
  // No run yet is a 404; anything else is a failure.
  if (latest.error && !run && !(latest.error instanceof ApiError && latest.error.status === 404))
    return <ErrorBlock what="the emergency run" error={latest.error} retry={() => latest.refetch()} />
  if (run?.state === "running") return <Running run={run} />
  if (run?.state === "done" && closed !== run.id) return <After run={run} close={() => setClosed(run.id)} />
  return (
    <>
      <Before cancelled={run?.state === "cancelled" ? run : undefined} />
      <SigningKeys />
    </>
  )
}

/** A list of steps while it loads: a mark, what it is, and what goes with it. */
function LoadingRows({
  rows,
  heightOf,
}: {
  rows: [title: React.ReactNode, detail: React.ReactNode][]
  /** Of things to tick off, whose text may wrap. */
  heightOf?: (row: number) => number | undefined
}) {
  return (
    <ul className="border-t border-divider text-sm">
      {rows.map(([title, detail], n) => (
        <li
          key={n}
          style={{ height: heightOf?.(n) }}
          className="flex min-h-14 items-center gap-3 border-b border-divider py-2.5"
        >
          <Skeleton className={cn("shrink-0", heightOf ? "size-4 rounded-sm" : "size-5 rounded-full")} />
          <span className="flex min-w-0 flex-1 flex-col gap-0.5">
            <span className="font-medium">{title}</span>
            {detail && <span className="text-muted-foreground">{detail}</span>}
          </span>
        </li>
      ))}
    </ul>
  )
}

/** A note to oneself in this browser; without storage it lasts as long as the page. */
function useStored(key: string): [string, (value: string) => void] {
  const [value, setValue] = useState(() => {
    try {
      return window.localStorage.getItem(key) ?? ""
    } catch {
      return ""
    }
  })
  return [
    value,
    (next) => {
      setValue(next)
      try {
        window.localStorage.setItem(key, next)
      } catch {}
    },
  ]
}

function Before({ cancelled }: { cancelled?: Run }) {
  const preview = useApiQuery<Preview>(["emergency", "preview"], "/v1/admin/breakglass/preview", 30_000)
  const p = preview.data
  const own = useCount("own-keys", p && Number(Boolean(p.own_keys))) === 1
  // Which keys were ready the last time, a bit each, and what could be done next.
  const names = Object.keys(keys)
  const ready = useCount(
    "ready",
    p?.checks.reduce((bits, c) => bits + (c.ok ? 1 << names.indexOf(c.name) : 0), 0),
  )
  const all = p?.checks.every((c) => c.ok)
  const next = useCount("next", p && (all ? 1 : p.own_keys ? 2 : 0))
  if (preview.isError && !p)
    return <ErrorBlock what="the emergency check" error={preview.error} retry={() => preview.refetch()} />
  return (
    <>
      <Panel title="After a break-in">
        <p className="max-w-prose text-sm text-muted-foreground">
          If somebody got into this server, they may have copied its secret keys, and a new password does not stop
          those. This replaces every key and signs everyone out.{" "}
          {own
            ? "First the server makes the new keys, then you replace the old ones."
            : "First the new keys must be on the server, beside the old ones."}
        </p>
        {cancelled && (
          <p className="text-sm text-muted-foreground">
            The last run was cancelled <Time iso={cancelled.updated_at} relative />. A new one finishes what it left.
          </p>
        )}
        {/* A server that makes its keys itself has nothing to prepare by hand. */}
        {!own && (
          <ul className="border-t border-divider text-sm" data-emergency-checks>
            {!p &&
              names.map((name, n) => (
                <li key={name} className="flex min-h-14 items-center gap-3 border-b border-divider py-2.5">
                  <Skeleton className="size-5 shrink-0 rounded-full" />
                  <span className="flex min-w-0 flex-col gap-0.5">
                    <span className="font-medium">{keys[name].title}</span>
                    <span className="wrap-anywhere">
                      <SentenceSkeleton>
                        {ready & (1 << n) ? "The new one is on the server." : keys[name].step}
                      </SentenceSkeleton>
                    </span>
                  </span>
                </li>
              ))}
            {p?.checks.map((c) => (
              <li
                key={c.name}
                className="flex min-h-14 items-center gap-3 border-b border-divider py-2.5"
                data-check={c.name}
                data-ok={c.ok}
              >
                {c.ok ? (
                  <CheckCircleIcon weight="fill" className="size-5 shrink-0 text-success" />
                ) : (
                  <CircleIcon className="size-5 shrink-0 text-muted-foreground" />
                )}
                <span className="flex min-w-0 flex-col gap-0.5">
                  <span className="font-medium">{keys[c.name]?.title ?? c.name}</span>
                  <span className="wrap-anywhere text-muted-foreground">
                    {c.ok ? "The new one is on the server." : (keys[c.name]?.step ?? c.detail)}
                  </span>
                </span>
              </li>
            ))}
          </ul>
        )}
      </Panel>
      {next === 2 && <MakeKeys />}
      {next === 1 && <Start preview={p} />}
    </>
  )
}

/** The server's first step where it made its keys itself. */
function MakeKeys() {
  const queryClient = useQueryClient()
  const [code, setCode] = useState("")
  return (
    <DangerZone>
      <ActionDialog
        title="Make new keys?"
        description="The server makes them beside the old ones and starts again, which takes a few seconds. Nobody is signed out yet."
        target="breakglass"
        submitLabel="Make new keys"
        pendingLabel="Making new keys…"
        valid={isCode(code)}
        trigger={(open) => (
          <DangerRow
            title="1. Make the new keys"
            description="Nothing changes for anybody. After this you can replace the old ones."
            action="Make new keys"
            onAction={open}
          />
        )}
        run={(h) => operatorAction("POST", "/v1/admin/breakglass/keys", h, { totp_code: code })}
        onDone={() => startsAgain(queryClient)}
      >
        {(error) => <CodeField value={code} onChange={setCode} error={error} />}
      </ActionDialog>
    </DangerZone>
  )
}

/** The server answers again a few seconds after its keys changed. */
const startsAgain = (queryClient: QueryClient) => {
  for (const wait of [5000, 10_000, 20_000])
    setTimeout(() => void queryClient.invalidateQueries({ queryKey: ["emergency"] }), wait)
}

function Start({ preview: p }: { preview?: Preview }) {
  if (!p)
    return (
      <DangerZone>
        <DangerRow
          title="Replace the keys now"
          description={
            <SentenceSkeleton>
              Signs out 1,000 sign-ins and tokens and 2 operators. 1,000 of 1,000 machines are online and get the new
              keys now, the others when they are back.
            </SentenceSkeleton>
          }
          action="Replace the keys"
          disabled
          onAction={() => {}}
        />
      </DangerZone>
    )
  return (
    <DangerZone>
      <StartRow
        description={`Signs out ${count(sum(p.sessions_and_tokens_to_revoke), "sign-in or token", "sign-ins and tokens")} and ${count(p.other_operator_sessions_to_revoke, "operator", "operators")}. ${formatCount(p.machines_expected_to_pick_up)} of ${count(p.machines, "machine", "machines")} are online and get the new keys now, the others when they are back.`}
      />
    </DangerZone>
  )
}

function StartRow({ description }: { description: string }) {
  const [reason, setReason] = useState("")
  const [code, setCode] = useState("")
  const [oldest, setOldest] = useState("")
  return (
    <ActionDialog
      title="Replace every key?"
      description="Everyone is signed out, except you. It runs in steps you can watch and can’t be undone."
      target="breakglass"
      destructive
      confirmName={phrase}
      submitLabel="Replace the keys"
      pendingLabel="Replacing the keys…"
      valid={reason.trim().length >= 8 && isCode(code) && (oldest === "" || isVersion(oldest))}
      trigger={(open) => (
        <DangerRow title="Replace the keys now" description={description} action="Replace the keys" onAction={open} />
      )}
      run={(h) =>
        operatorAction(
          "POST",
          "/v1/admin/breakglass/runs",
          { ...h, reason: reason.trim() },
          { phrase, reason: reason.trim(), totp_code: code, ...(oldest && { floor_version: oldest }) },
        )
      }
    >
      {(error) => (
        <>
          <LongField
            label="Reason"
            value={reason}
            onChange={setReason}
            maxLength={500}
            rows={2}
            hint="Kept in the audit log. At least 8 letters."
          />
          <CodeField value={code} onChange={setCode} error={error} />
          <TextField
            label="Refuse versions of pb before"
            optional
            value={oldest}
            onChange={(v) => setOldest(v.trim())}
            placeholder="2026.12.23.1"
            hint="Only when an old version is part of the problem."
          />
        </>
      )}
    </ActionDialog>
  )
}

function Running({ run }: { run: Run }) {
  const now = run.stages.find((s) => s.state === "running")
  const pickup = now && run.pickups?.[now.name]
  const missing = pickup?.machines.filter((m) => !m.picked_up) ?? []
  const last = run.stages.find((s) => s.name === "retire")?.detail.mint_withdraw_at
  return (
    <>
      <Panel
        title="Replacing the keys"
        action={
          <ActionDialog
            title="Stop here?"
            description="It stops after this step. What is done stays done, and a new run finishes the rest."
            target={run.id}
            destructive
            reason
            submitLabel="Stop"
            pendingLabel="Stopping…"
            trigger={(open) => <DangerButton onClick={open}>Stop</DangerButton>}
            run={(h) => operatorAction("POST", `/v1/admin/breakglass/runs/${encodeURIComponent(run.id)}/cancel`, h)}
          />
        }
      >
        <KeptLines name="intro">
          <p className="text-sm text-muted-foreground">
            Started <Time iso={run.started_at} relative />. {run.reason}
          </p>
        </KeptLines>
        <Steps run={run} />
        {run.last_error && (
          <p role="alert" className="flex items-center gap-2 text-sm text-destructive">
            <WarningCircleIcon className="size-4 shrink-0" />
            {run.last_error} It is tried again by itself.
          </p>
        )}
        {typeof last === "string" && now?.name === "retire" && (
          <p className="text-sm text-muted-foreground">
            The last old key goes <Time iso={last} relative />.
          </p>
        )}
      </Panel>
      <KeptPart name="missing">
        {pickup ? (
          <Panel
            title={`${formatCount(pickup.picked_up)} of ${count(pickup.expected, "machine", "machines")} have the new keys`}
          >
            <Table
              items={missing}
              rowKey={(m) => m.machine_id}
              empty="None is missing."
              columns={[
                {
                  header: "Still missing",
                  cell: (m) => (
                    <Name
                      title={<RecordLink href={machineHref(m.machine_id)}>{m.name || "Unnamed machine"}</RecordLink>}
                    />
                  ),
                },
                {
                  header: "System",
                  className: "hidden w-40 sm:table-cell xl:w-[16%]",
                  cell: (m) => formatPlatform(m.platform),
                },
                {
                  header: "Last asked",
                  className: "w-40 xl:w-[16%]",
                  cell: (m) => <Time iso={m.fetched_at} relative />,
                },
              ]}
            />
          </Panel>
        ) : null}
      </KeptPart>
    </>
  )
}

function Steps({ run }: { run: Run }) {
  return (
    <ol className="border-t border-divider text-sm">
      {run.stages
        .filter((s) => s.state !== "skipped")
        .map((s) => (
          <li
            key={s.name}
            className="flex min-h-14 items-center gap-3 border-b border-divider py-2.5"
            data-stage={s.name}
            data-stage-state={s.state}
          >
            {s.state === "done" ? (
              <CheckCircleIcon weight="fill" className="size-5 shrink-0 text-success" />
            ) : s.state === "running" ? (
              <CircleNotchIcon className="size-5 shrink-0 animate-spin text-muted-foreground" />
            ) : (
              <CircleIcon className="size-5 shrink-0 text-muted-foreground/50" />
            )}
            <span className="flex min-w-0 flex-col gap-0.5">
              <span className={s.state === "pending" ? "text-muted-foreground" : "font-medium"}>
                {steps[s.name].title}
              </span>
              {s.state === "running" && <span className="text-muted-foreground">{steps[s.name].detail}</span>}
            </span>
          </li>
        ))}
    </ol>
  )
}

const afterOldKeys = "Leave only the new ones in its settings, then deploy."
const afterAuthority = "Within 72 hours of learning of it, when personal data was affected."

/** What only people can do once the server is done, to tick off. */
function After({ run, close }: { run: Run; close: () => void }) {
  const queryClient = useQueryClient()
  const sells = useFeature("billing")
  const [stored, setStored] = useStored(`emergency-${run.id}`)
  const done = new Set(stored.split("|").filter(Boolean))
  const ownKeys = run.preview.own_keys
  const items: { id: string; title: string; detail: React.ReactNode; link?: string }[] = [
    {
      id: "old-keys",
      title: "Take the old keys off the server",
      detail: ownKeys ? "The server removes them and starts again, which takes a few seconds." : afterOldKeys,
    },
    ...run.preview.third_party_checklist.map((p) => ({
      id: p.name,
      title: `New password for ${p.name}`,
      detail: `${sentence(p.what)}. ${sentence(p.where)}.`,
      link: p.link,
    })),
    {
      id: "authority",
      title: "Tell the data protection authority",
      detail: afterAuthority,
    },
    {
      id: "customers",
      title: "Tell customers",
      detail: sells ? (
        <>
          Within 48 hours, by mail from{" "}
          <Link className="underline underline-offset-4" href="/announcements">
            Announcements
          </Link>
          .
        </>
      ) : (
        "Within 48 hours."
      ),
    },
  ]
  const [list] = useKeptRows("things", true)
  const left = items.filter((i) => !done.has(i.id)).length
  const tick = (id: string, on: boolean) => {
    if (on) done.add(id)
    else done.delete(id)
    setStored([...done].join("|"))
  }
  return (
    <Panel
      title="The keys are replaced"
      action={
        <Button size="lg" variant={left === 0 ? "default" : "outline"} disabled={left > 0} onClick={close}>
          Finish
        </Button>
      }
    >
      <KeptLines name="intro">
        <p className="text-sm text-muted-foreground">
          Done <Time iso={run.finished_at ?? run.updated_at} relative />.{" "}
          {left > 0 ? `${count(left, "thing", "things")} left to do by hand.` : "Nothing left to do."}
        </p>
      </KeptLines>
      <ul ref={list} className="border-t border-divider text-sm">
        {items.map((i) => (
          <li key={i.id} className="border-b border-divider">
            <div className="flex min-h-14 items-center gap-3 py-2.5">
              <Checkbox
                id={`after-${i.id}`}
                checked={done.has(i.id)}
                disabled={ownKeys && i.id === "old-keys"}
                onCheckedChange={(v) => tick(i.id, v === true)}
              />
              <Label htmlFor={`after-${i.id}`} className="min-w-0 flex-1 flex-col items-stretch gap-0.5">
                <span className={done.has(i.id) ? "text-muted-foreground line-through" : "font-medium"}>{i.title}</span>
                <span className="text-muted-foreground">{i.detail}</span>
              </Label>
              {ownKeys && i.id === "old-keys" && !done.has(i.id) && (
                <ActionDialog
                  title="Remove the old keys?"
                  description="The server starts again with the new ones only."
                  target="breakglass"
                  destructive
                  submitLabel="Remove"
                  pendingLabel="Removing…"
                  trigger={(open) => <DangerButton onClick={open}>Remove</DangerButton>}
                  run={(h) => operatorAction("POST", "/v1/admin/breakglass/keys/drop-old", h)}
                  onDone={() => {
                    tick("old-keys", true)
                    startsAgain(queryClient)
                  }}
                />
              )}
              {i.link && (
                <a
                  className="shrink-0 text-muted-foreground underline-offset-4 hover:text-foreground hover:underline"
                  href={i.link}
                  target="_blank"
                  rel="noreferrer"
                >
                  Open
                </a>
              )}
            </div>
          </li>
        ))}
      </ul>
    </Panel>
  )
}

/** One leaked key can be revoked alone; the one in use can't. */
function SigningKeys() {
  const signing = useApiQuery<{ items: Schemas["OperatorSigningKey"][] }>(
    ["signing-keys"],
    "/v1/admin/mint/signing-keys",
  )
  // Only the key in use: nothing here can be revoked.
  const some = useCount("signing", signing.data && Number(signing.data.items.some((k) => !k.active)))
  if (some === 0 && !signing.isError) return null
  return (
    <Panel
      title="Keys that sign machine credentials"
      info="When only an old one leaked, revoke it here instead of replacing everything."
    >
      {signing.isError && !signing.data ? (
        <ErrorBlock what="the keys" error={signing.error} retry={() => signing.refetch()} />
      ) : (
        <Table
          items={signing.data?.items}
          placeholders={2}
          rowKey={(k) => k.key_id}
          empty="No keys yet."
          actions={(k) =>
            k.active || k.revoked_at
              ? []
              : [
                  {
                    key: "revoke",
                    label: "Revoke",
                    destructive: true,
                    dialog: (c) => (
                      <ActionDialog
                        {...c}
                        title={`Revoke ${k.key_id}?`}
                        description="Everything it signed stops working now: machines that use it are offline until they renew, up to an hour. It can’t be undone."
                        target={k.key_id}
                        destructive
                        reason
                        confirmName={k.key_id}
                        submitLabel="Revoke"
                        pendingLabel="Revoking…"
                        run={(h) =>
                          operatorAction(
                            "POST",
                            `/v1/admin/mint/signing-keys/${encodeURIComponent(k.key_id)}/revoke`,
                            h,
                            {},
                          )
                        }
                      />
                    ),
                  },
                ]
          }
          columns={[
            { header: "Key", cell: (k) => <Name title={k.key_id} /> },
            {
              header: "Reason",
              className: "hidden w-1/3 md:table-cell xl:w-[38%]",
              empty: true,
              cell: (k) => k.reason,
            },
            {
              header: "State",
              className: "w-40 xl:w-[16%]",
              cell: (k) =>
                k.revoked_at ? (
                  "Revoked"
                ) : k.active ? (
                  <span className="text-foreground">Signs now</span>
                ) : k.withdrawn ? (
                  "No longer trusted"
                ) : (
                  "Still trusted"
                ),
            },
            {
              header: "Revoked",
              className: "hidden w-36 sm:table-cell xl:w-[15%]",
              empty: true,
              cell: (k) => (k.revoked_at ? <Time iso={k.revoked_at} relative /> : ""),
            },
          ]}
        />
      )}
    </Panel>
  )
}
