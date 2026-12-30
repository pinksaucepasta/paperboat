"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { Button } from "@/components/button"
import { ErrorBlock } from "@/components/error-block"
import { ChoiceField, TextField } from "@/components/fields"
import { Label } from "@/components/label"
import { Facts, Panel } from "@/components/page"
import type { DialogControl } from "@/components/row-menu"
import { Checkbox } from "@/components/ui/checkbox"
import { Skeleton } from "@/components/ui/skeleton"
import { operatorAction, useApiQuery, type Schemas } from "@/lib/api"
import { useEditing } from "@/lib/use-editing"

type Plan = Schemas["BackupPlan"]

const path = "/v1/admin/settings/backups"
const own = "own"
const schedules = [
  { value: "0 * * * *", label: "Every hour" },
  { value: "0 1 * * *", label: "Every day at 01:00" },
  { value: "0 1 * * 0", label: "Every Sunday at 01:00" },
]

/** When the database is backed up and for how long; where to stands under "Set during setup". */
export function Backups() {
  const query = useApiQuery<Plan>(["backup-plan"], path)
  const [editing, setEditing] = useEditing(query)
  const plan = query.data
  if (plan?.state === "elsewhere") return null
  return (
    <Panel
      title="Backups"
      action={
        plan?.state === "on" && (
          <Button size="lg" variant="outline" onClick={() => setEditing(true)}>
            Change
          </Button>
        )
      }
    >
      {query.isError && !plan ? (
        <ErrorBlock what="when backups run" error={query.error} retry={() => query.refetch()} />
      ) : !plan ? (
        <Skeleton className="h-32 w-full" />
      ) : plan.state === "off" ? (
        <p className="text-sm text-muted-foreground">
          The database is not backed up. Run pbh on its machine and choose where backups go.
        </p>
      ) : plan.state === "unknown" ? (
        <p className="text-sm text-muted-foreground">The database’s machine has not reported yet.</p>
      ) : (
        <Facts
          single
          rows={[
            ["Runs", schedules.find((s) => s.value === plan.schedule)?.label ?? `Cron ${plan.schedule}`],
            ["Every change in between", plan.any_second ? "Saved" : "Not saved"],
            ["Kept", plan.keep_days === 1 ? "1 day" : `${plan.keep_days} days`],
          ]}
        />
      )}
      {plan && editing && <EditDialog open onOpenChange={setEditing} saved={plan} />}
    </Panel>
  )
}

function EditDialog({ saved, ...control }: DialogControl & { saved: Plan }) {
  const [when, setWhen] = useState(schedules.some((s) => s.value === saved.schedule) ? saved.schedule : own)
  const [cron, setCron] = useState(saved.schedule)
  const [every, setEvery] = useState(saved.any_second)
  const [days, setDays] = useState(String(saved.keep_days))
  const [sure, setSure] = useState(false)
  const schedule = when === own ? cron.trim() : when
  const keep = /^\d{1,4}$/.test(days.trim()) ? Number(days) : NaN
  const deletes = keep < saved.keep_days
  const valid = keep >= 1 && keep <= 3650 && schedule.split(/\s+/).length === 5 && (!deletes || sure)
  return (
    <ActionDialog
      {...control}
      title="Change backups"
      target="backup-plan"
      destructive={deletes}
      submitLabel="Save"
      pendingLabel="Saving…"
      valid={valid}
      run={(h) =>
        operatorAction("PUT", path, h, {
          schedule,
          any_second: every,
          keep_days: keep,
          delete_older: deletes && sure,
        })
      }
    >
      <ChoiceField
        label="How often"
        value={when}
        options={[...schedules, { value: own, label: "Own schedule" }]}
        onChange={setWhen}
      />
      {when === own && (
        <TextField label="Cron schedule" placeholder="0 */6 * * *" spellCheck={false} value={cron} onChange={setCron} />
      )}
      <TextField label="Days kept" inputMode="numeric" hint="1 to 3650" value={days} onChange={setDays} />
      <Label className="flex items-center gap-2 text-sm">
        <Checkbox checked={every} onCheckedChange={(on) => setEvery(on === true)} />
        Also save every change in between
      </Label>
      {deletes && (
        <Label className="flex items-center gap-2 text-sm">
          <Checkbox checked={sure} onCheckedChange={(on) => setSure(on === true)} />
          Delete older backups for good
        </Label>
      )}
    </ActionDialog>
  )
}
