"use client"

import { useRouter } from "next/navigation"
import type { Machine } from "@/lib/api"
import { useMachineDomains } from "@/lib/machine-domains"
import { Input } from "@/components/input"
import { DeviceIcon } from "@/components/device-icon"
import { EditPencil, InPlaceButtons, inPlaceInput } from "@/components/in-place"
import { DeviceTypePicker } from "@/components/device-type-picker"
import { useMachineEdit } from "@/components/machine-edit"
import { MachineDot } from "@/components/machine-status"
import { PhoneDot } from "@/components/phone-rows"
import { isPhone } from "@/lib/phones"
import { RemoveMachineDialog } from "@/components/machine-remove"
import { DangerRow, DangerZone as DangerZonePanel } from "@/components/section"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"
import { PageTitle } from "@/components/page-main"

/**
 * The machine's name with its status dot. Hovering shows a pencil; editing happens in the title
 * itself (same type, a faint underline), with Enter to save and Escape to cancel.
 */
export function MachineTitle({ machine }: { machine: Machine }) {
  const [editing, setEditing] = useShellState<boolean>("machine-identity.tsx:editing")
  if (editing) return <TitleEditor machine={machine} onDone={() => setEditing(false)} />
  return (
    <div className="group/title flex min-w-0 flex-col gap-1">
      <div className="flex min-w-0 items-center gap-1">
        <DeviceIcon type={machine.device_type} className="mr-1 size-6" />
        <PageTitle>{machine.alias}</PageTitle>
        {/* The dot takes its place from the size of the text it is beside. */}
        {isPhone(machine) ? (
          <PhoneDot
            phone={machine}
            letters={/^[a-z]/.test(machine.alias) ? "small" : undefined}
            className="ml-1.5 text-2xl"
          />
        ) : (
          <MachineDot machine={machine} className="ml-1.5 text-2xl" />
        )}
        {machine.can_manage && (
          <EditPencil label="Edit name" returned={editing === false} onClick={() => setEditing(true)} />
        )}
      </div>
    </div>
  )
}

function TitleEditor({ machine, onDone }: { machine: Machine; onDone: () => void }) {
  const edit = useMachineEdit(machine, onDone)
  const [domain] = useMachineDomains()
  const nameChanged = edit.finalName !== machine.alias
  return (
    <form
      className="flex min-w-0 flex-col gap-1"
      onSubmit={(event) => {
        event.preventDefault()
        edit.submit()
      }}
      onKeyDown={(event) => event.key === "Escape" && !edit.save.isPending && onDone()}
    >
      <div className="flex min-w-0 items-center gap-1">
        <DeviceTypePicker
          compact
          value={edit.deviceType}
          detected={machine.device_type_detected}
          onChange={edit.setDeviceType}
          disabled={edit.save.isPending}
        />
        <Input
          autoFocus
          aria-label="Name"
          value={edit.name}
          maxLength={machine.app ? 120 : undefined}
          onChange={(event) => edit.setName(event.target.value)}
          aria-invalid={Boolean(edit.problem)}
          size={Math.max(edit.name.length, 4)}
          className={`${inPlaceInput} font-heading text-2xl font-semibold tracking-tight md:text-2xl`}
          autoComplete="off"
          spellCheck={false}
        />
        <InPlaceButtons pending={edit.save.isPending} invalid={Boolean(edit.problem)} onCancel={onDone} />
      </div>
      {(edit.problem || edit.save.isError || nameChanged) && (
        <p className={edit.problem || edit.save.isError ? "text-xs text-destructive" : "text-xs text-muted-foreground"}>
          {edit.save.isError ? (
            <ErrorMessage error={edit.save.error} />
          ) : (
            (edit.problem ??
            (domain && !machine.app && (
              <>
                Reachable as <span className="font-mono">{`${edit.finalName}.${domain}`}</span>
              </>
            )))
          )}
        </p>
      )}
    </form>
  )
}

/** The end of the Overview, set apart like GitHub's and Vercel's danger zones. */
export function DangerZone({ machine }: { machine: Machine }) {
  const router = useRouter()
  const [confirming, setConfirming] = useShellState("machine-identity.tsx:confirming", false)
  if (!machine.can_manage) return null

  return (
    <DangerZonePanel>
      <DangerRow
        title="Remove machine"
        description="It loses access right away and its open sessions end."
        action="Remove"
        onAction={() => setConfirming(true)}
      />
      {confirming && (
        <RemoveMachineDialog
          machine={machine}
          onClose={() => setConfirming(false)}
          onRemoved={() => router.push("/")}
        />
      )}
    </DangerZonePanel>
  )
}
