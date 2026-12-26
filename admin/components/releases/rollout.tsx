"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { BarChart } from "@/components/bar-chart"
import { ChoiceField, LongField, optionsOf, TextField } from "@/components/fields"
import { Facts, Panel } from "@/components/page"
import { ActionMenu, type DialogControl, type RowAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { Input } from "@/components/input"
import { operatorAction, type ActionHeaders, type Schemas } from "@/lib/api"
import { count, formatCount, formatPlatform } from "@/lib/format"
import {
  aheadOf,
  isVersion,
  joinFiles,
  latestDecisions,
  releaseFiles,
  type Decision,
  type SignedDecision,
} from "@/lib/releases"
import { useTimeFormat } from "@/lib/use-time-format"

type Rollout = Schemas["OperatorFleetRollout"]

const targets: Record<string, string> = {
  "darwin/arm64": "macOS, Apple silicon",
  "linux/amd64": "Linux, x86",
  "linux/arm64": "Linux, ARM",
  "windows/amd64": "Windows, x86",
  "windows/arm64": "Windows, ARM",
}
export const targetName = (d: Pick<Decision, "platform" | "architecture">) =>
  targets[`${d.platform}/${d.architecture}`] ?? `${formatPlatform(d.platform)}, ${d.architecture}`

type Wanted = Pick<Decision, "version" | "platform" | "architecture" | "action"> & { share: number }

/** Asks for the same decision on every system, one request each; nothing changes until each is signed. */
async function ask(h: ActionHeaders, wanted: Wanted[], signed: SignedDecision[]) {
  for (const w of wanted) {
    const release_id = `rel_${w.version}`
    await operatorAction(
      "POST",
      "/v1/admin/release-authority/requests",
      { ...h, target: release_id, key: `${h.key}-${w.platform}-${w.architecture}`.slice(0, 128) },
      {
        action: w.action,
        release_id,
        version: w.version,
        platform: w.platform,
        architecture: w.architecture,
        policy_revision: aheadOf(w, signed),
        rollout_percentage: w.action === "promote" ? w.share : 0,
      },
    )
  }
}

const signNote = "Nothing changes until the request is signed and the signed file is added here."

function ShareField({ value, onChange }: { value: string; onChange: (v: string) => void }) {
  return (
    <TextField
      label="Share of machines"
      value={value}
      onChange={onChange}
      inputMode="numeric"
      hint="From 1 to 100 percent."
    />
  )
}
const shareOf = (text: string) => (/^\d{1,3}$/.test(text) && +text >= 1 && +text <= 100 ? +text : undefined)

/** Change the decision about a version that is out, on every system it is on. */
function DecideDialog({
  version,
  action,
  title,
  description,
  submitLabel,
  pendingLabel,
  share: start = 100,
  signed,
  ...control
}: {
  version: string
  action: Decision["action"]
  title: string
  description: string
  submitLabel: string
  pendingLabel: string
  share?: number
  signed: SignedDecision[]
} & DialogControl) {
  const [typed, setTyped] = useState(String(start))
  const share = shareOf(typed)
  const on = latestDecisions(signed).filter((d) => d.version === version)
  return (
    <ActionDialog
      {...control}
      title={title}
      description={`${description} ${signNote}`}
      target={`rel_${version}`}
      destructive={action === "revoke" || action === "quarantine"}
      submitLabel={submitLabel}
      pendingLabel={pendingLabel}
      valid={on.length > 0 && (action !== "promote" || share !== undefined)}
      run={(h) =>
        ask(
          h,
          on.map((d) => ({ ...d, action, share: share ?? 0 })),
          signed,
        )
      }
    >
      {action === "promote" && <ShareField value={typed} onChange={setTyped} />}
    </ActionDialog>
  )
}

/** Send a new version out. */
export function RollOutDialog({
  latest,
  signed,
  ...control
}: { latest?: string; signed: SignedDecision[] } & DialogControl) {
  const [version, setVersion] = useState(latest ?? "")
  const [system, setSystem] = useState("all")
  const [typed, setTyped] = useState("10")
  const share = shareOf(typed)
  const chosen = system === "all" ? Object.keys(targets) : [system]
  return (
    <ActionDialog
      {...control}
      title="Roll out a version"
      description={signNote}
      target={`rel_${version}`}
      submitLabel="Ask for signatures"
      pendingLabel="Asking for signatures…"
      valid={isVersion(version) && share !== undefined}
      run={(h) =>
        ask(
          h,
          chosen.map((t) => ({
            version,
            action: "promote",
            share: share!,
            platform: t.split("/")[0],
            architecture: t.split("/")[1],
          })),
          signed,
        )
      }
    >
      <TextField label="Version" value={version} onChange={(v) => setVersion(v.trim())} placeholder="2026.12.23.1" />
      <ChoiceField
        label="System"
        value={system}
        onChange={setSystem}
        options={optionsOf({ all: "All systems", ...targets })}
      />
      <ShareField value={typed} onChange={setTyped} />
    </ActionDialog>
  )
}

/** Add the file the signers returned; it is acted on at once. */
export function SignedFileDialog(control: DialogControl) {
  const [text, setText] = useState("")
  const files = releaseFiles(text)
  const wrong = text.trim() !== "" && !files
  return (
    <ActionDialog
      {...control}
      wide
      title="Add the signed file"
      description="Machines act on it at once. Only a newer signed decision replaces it."
      target={files?.[0].release_id ?? "release"}
      submitLabel="Add"
      pendingLabel="Adding…"
      valid={files !== undefined}
      // One at a time, each with its own retry key: trying again after a failure repeats none of those already taken.
      run={async (h) => {
        for (const [i, file] of files!.entries())
          await operatorAction(
            "POST",
            "/v1/admin/release-authority/bundles",
            { ...h, target: file.release_id, key: `${h.key}-${i}`.slice(0, 128) },
            file,
          )
      }}
    >
      <Input
        type="file"
        accept=".json,application/json"
        multiple
        aria-label="Choose the signed file"
        onChange={async (e) => {
          const chosen = [...(e.target.files ?? [])]
          if (chosen.length > 0) setText(joinFiles(await Promise.all(chosen.map((f) => f.slice(0, 640 << 10).text()))))
        }}
      />
      <LongField
        label="Signed file"
        value={text}
        onChange={setText}
        rows={8}
        className="font-mono text-xs"
        spellCheck={false}
        wrong={wrong}
        hint={wrong ? "This is not a signed release file." : "Choose the file, or paste all of it."}
      />
    </ActionDialog>
  )
}

function stateOf(r: Rollout) {
  if (r.action === "pause") return "Paused"
  if (r.action === "quarantine") return "Stopped, may not be installed"
  if (r.action === "revoke") return "Withdrawn"
  return r.rollout_percentage >= 100 ? "Going to every machine" : `Going to ${r.rollout_percentage}% of machines`
}

/** The version that goes out now: how far it is, and what can be decided about it (when signing is set up). */
export function CurrentRelease({
  rollout: r,
  latest,
  signed,
}: {
  rollout?: Rollout
  latest?: string
  signed?: SignedDecision[]
}) {
  const time = useTimeFormat()
  const reachable = r ? r.updated + r.older : 0
  const share = (part: number, whole: number) => (whole > 0 ? Math.round((part / whole) * 100) : 0)
  const version = r?.version ?? latest
  const actions: RowAction[] = r && signed ? decisions(r, signed) : []
  return (
    <Panel
      title="Current release"
      action={actions.length > 0 && <ActionMenu label="Current release" actions={actions} />}
    >
      <Facts
        rows={[
          ["Version", version ?? "None yet"],
          r && ["Out since", <Time key="t" iso={r.started_at} />],
          r && ["State", stateOf(r)],
          r && ["Systems", r.platforms.map(formatPlatform).join(", ")],
          r && [
            "Updated",
            `${share(r.updated, reachable)}%, ${formatCount(r.updated)} of ${count(reachable, "machine", "machines")}`,
          ],
          r && [
            "Did not work",
            r.failed + r.rolled_back === 0 ? "None" : count(r.failed + r.rolled_back, "machine", "machines"),
          ],
          r && r.offline_since_start > 0 && ["Not seen since", count(r.offline_since_start, "machine", "machines")],
        ]}
      />
      {r && r.series.length > 1 && (
        <div className="flex flex-col gap-3 pt-3">
          <p className="text-xs text-muted-foreground">Share of machines updated, per day</p>
          <BarChart
            title="Share of machines on this version or a newer one"
            className="h-32"
            bars={r.series.map((d) => ({
              key: d.day,
              label: time.date(`${d.day}T12:00:00Z`, "day"),
              value: share(d.updated, d.total),
              text: `${share(d.updated, d.total)}% updated, ${formatCount(d.updated)} of ${formatCount(d.total)}`,
            }))}
          />
        </div>
      )}
    </Panel>
  )
}

function decisions(r: Rollout, signed: SignedDecision[]): RowAction[] {
  const common = { version: r.version, signed }
  const going = r.action === "promote"
  return [
    going
      ? {
          key: "pause",
          label: "Pause",
          dialog: (c) => (
            <DecideDialog
              {...c}
              {...common}
              action="pause"
              title={`Pause ${r.version}?`}
              description="No more machines get it. Who has it keeps it."
              submitLabel="Ask for signatures"
              pendingLabel="Asking for signatures…"
            />
          ),
        }
      : {
          key: "continue",
          label: "Continue",
          dialog: (c) => (
            <DecideDialog
              {...c}
              {...common}
              action="promote"
              share={r.rollout_percentage || 100}
              title={`Continue ${r.version}?`}
              description="Machines get it again."
              submitLabel="Ask for signatures"
              pendingLabel="Asking for signatures…"
            />
          ),
        },
    ...(going
      ? [
          {
            key: "share",
            label: "Change the share",
            dialog: (c) => (
              <DecideDialog
                {...c}
                {...common}
                action="promote"
                share={r.rollout_percentage}
                title={`Who gets ${r.version}`}
                description="A larger share sends it to more machines."
                submitLabel="Ask for signatures"
                pendingLabel="Asking for signatures…"
              />
            ),
          } satisfies RowAction,
        ]
      : []),
    ...(r.action === "quarantine"
      ? []
      : [
          {
            key: "stop",
            label: "Stop installs",
            destructive: true,
            dialog: (c) => (
              <DecideDialog
                {...c}
                {...common}
                action="quarantine"
                title={`Stop ${r.version}?`}
                description="Nobody can install it while you look into it. You can continue it."
                submitLabel="Ask for signatures"
                pendingLabel="Asking for signatures…"
              />
            ),
          } satisfies RowAction,
        ]),
    ...(r.action === "revoke"
      ? []
      : [
          {
            key: "withdraw",
            label: "Withdraw",
            destructive: true,
            dialog: (c) => (
              <DecideDialog
                {...c}
                {...common}
                action="revoke"
                title={`Withdraw ${r.version}?`}
                description="It counts as unsafe for good. Send out a newer version instead."
                submitLabel="Ask for signatures"
                pendingLabel="Asking for signatures…"
              />
            ),
          } satisfies RowAction,
        ]),
  ]
}
