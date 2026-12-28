"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { updateMachine, type Machine } from "@/lib/api"
import { nameProblem, normalizeName } from "@/lib/enrollment"
import { useMachineDomains } from "@/lib/machine-domains"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { DeviceTypePicker } from "@/components/device-type-picker"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"
import { cleanInput } from "@/lib/lowercase"

/** Name editing shared by the in-place title and the Edit dialog. */
export function useMachineEdit(machine: Machine, onSaved: () => void) {
  const queryClient = useQueryClient()
  const [name, setNameRaw] = useShellState("machine-edit.tsx:name", machine.alias)
  // An app's name is shown, not addressed: it is kept as typed, with its spaces and capitals.
  const app = Boolean(machine.app)
  const finalName = app ? name.trim() : name.replace(/-+$/, "")
  const problem = !finalName ? "A machine needs a name" : app ? undefined : nameProblem(finalName)
  const [deviceType, setDeviceType] = useShellState("machine-edit.tsx:deviceType", machine.device_type_override ?? "")
  const nameChanged = finalName !== machine.alias
  const typeChanged = deviceType !== (machine.device_type_override ?? "")
  const changed = nameChanged || typeChanged
  const save = useMutation({
    mutationFn: () =>
      updateMachine(machine.id, {
        ...(nameChanged && { alias: finalName }),
        ...(typeChanged && { device_type: deviceType }),
      }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ["machines"] })
      toast.success("Machine updated")
      onSaved()
    },
  })
  return {
    name,
    setName: (input: HTMLInputElement) => setNameRaw(app ? input.value : cleanInput(input, normalizeName)),
    finalName,
    deviceType,
    setDeviceType,
    problem,
    changed,
    save,
    submit: () => {
      if (!changed) return onSaved()
      if (!problem) save.mutate()
    },
  }
}

/** The Edit dialog, built to DESIGN.md's dialog rules. */
export function EditMachineDialog({ machine, onClose }: { machine: Machine; onClose: () => void }) {
  const edit = useMachineEdit(machine, onClose)
  const [domain] = useMachineDomains()
  return (
    <Dialog open onOpenChange={(next) => !next && !edit.save.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Edit machine</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            edit.submit()
          }}
        >
          <Field data-invalid={Boolean(edit.problem)} className="gap-1.5">
            <FieldLabel htmlFor="edit-name">Name</FieldLabel>
            <Input
              id="edit-name"
              value={edit.name}
              maxLength={machine.app ? 120 : undefined}
              onChange={(event) => edit.setName(event.target)}
              aria-invalid={Boolean(edit.problem)}
              autoComplete="off"
              spellCheck={false}
            />
            {edit.problem ? (
              <FieldError>{edit.problem}</FieldError>
            ) : (
              <p className="text-xs text-muted-foreground">
                {domain && !machine.app && (
                  <>
                    Reachable as <span className="font-mono">{`${edit.finalName}.${domain}`}</span>
                  </>
                )}
              </p>
            )}
          </Field>
          <Field className="gap-1.5">
            <FieldLabel htmlFor="edit-device-type">Icon</FieldLabel>
            <DeviceTypePicker
              id="edit-device-type"
              value={edit.deviceType}
              detected={machine.device_type_detected}
              onChange={edit.setDeviceType}
              disabled={edit.save.isPending}
            />
          </Field>
          {edit.save.isError && (
            <p className="text-sm text-destructive">
              <ErrorMessage error={edit.save.error} />
            </p>
          )}
          <DialogFooter>
            <Button type="button" variant="outline" size="lg" onClick={onClose} disabled={edit.save.isPending}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={Boolean(edit.problem) || edit.save.isPending}>
              {edit.save.isPending ? "Saving…" : "Save"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
