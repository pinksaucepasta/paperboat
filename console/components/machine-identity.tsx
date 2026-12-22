"use client"

import { CheckIcon, CircleNotchIcon, PencilSimpleIcon, XIcon } from "@phosphor-icons/react"
import { useRouter } from "next/navigation"
import type { Machine } from "@/lib/api"
import { useMachineHostnames } from "@/lib/machine-domains"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { DeviceIcon } from "@/components/device-icon"
import { DeviceTypePicker } from "@/components/device-type-picker"
import { useMachineEdit } from "@/components/machine-edit"
import { MachineDot } from "@/components/machine-status"
import { RemoveMachineDialog } from "@/components/machine-remove"
import { DangerZone as DangerZonePanel } from "@/components/section"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/**
 * The machine's name with its status dot. Hovering shows a pencil; editing happens in the title
 * itself (same type, a faint underline), with Enter to save and Escape to cancel.
 */
export function MachineTitle({ machine }: { machine: Machine }) {
  const [editing, setEditing] = useShellState("machine-identity.tsx:editing", false)
  if (editing) return <TitleEditor machine={machine} onDone={() => setEditing(false)} />
  return (
    <div className="group/title flex min-w-0 flex-col gap-1">
      <div className="flex min-w-0 items-center gap-1">
        <DeviceIcon type={machine.device_type} className="mr-1 size-6" />
        <h1 className="min-w-0 font-heading text-2xl font-semibold tracking-tight wrap-anywhere">{machine.alias}</h1>
        {/* The dot takes its place from the size of the text it is beside. */}
        <MachineDot machine={machine} className="ml-1.5 text-2xl" />
        {machine.can_manage && (
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label="Edit name"
            onClick={() => setEditing(true)}
            className="text-muted-foreground opacity-0 transition-opacity group-hover/title:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100"
          >
            <PencilSimpleIcon className="size-4" />
          </Button>
        )}
      </div>
    </div>
  )
}

const inPlace =
  "h-auto rounded-none border-0 border-b border-dashed border-border bg-transparent px-0 shadow-none focus-visible:border-ring focus-visible:ring-0 dark:bg-transparent"

function TitleEditor({ machine, onDone }: { machine: Machine; onDone: () => void }) {
  const edit = useMachineEdit(machine, onDone)
  const [hostname] = useMachineHostnames(edit.finalName)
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
          onChange={(event) => edit.setName(event.target.value)}
          aria-invalid={Boolean(edit.problem)}
          size={Math.max(edit.name.length, 4)}
          className={`${inPlace} w-auto max-w-full min-w-0 py-0 font-heading text-2xl font-semibold tracking-tight md:text-2xl`}
          autoComplete="off"
          spellCheck={false}
        />
        <Button
          type="submit"
          variant="ghost"
          size="icon-sm"
          aria-label="Save"
          disabled={Boolean(edit.problem) || edit.save.isPending}
        >
          {edit.save.isPending ? <CircleNotchIcon className="size-4 animate-spin" /> : <CheckIcon className="size-4" />}
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label="Cancel"
          onClick={onDone}
          disabled={edit.save.isPending}
        >
          <XIcon className="size-4" />
        </Button>
      </div>
      {(edit.problem || edit.save.isError || nameChanged) && (
        <p className={edit.problem || edit.save.isError ? "text-xs text-destructive" : "text-xs text-muted-foreground"}>
          {edit.save.isError ? (
            <ErrorMessage error={edit.save.error} />
          ) : (
            (edit.problem ??
            (hostname && (
              <>
                Reachable as <span className="font-mono">{hostname}</span>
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
    <DangerZonePanel
      title="Remove machine"
      description="It loses access right away and its open sessions end."
      action="Remove"
      onAction={() => setConfirming(true)}
    >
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
