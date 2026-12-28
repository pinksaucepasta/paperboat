"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { toast } from "sonner"
import { useWorkspace } from "@/lib/api"
import {
  changePort,
  openPortUrl,
  readableName,
  renameService,
  serviceNamePattern,
  validPort,
  type Service,
} from "@/lib/services"
import { ErrorMessage } from "@/components/error-reference"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { cleanInput } from "@/lib/lowercase"

export const nameRule = "Use lowercase letters, digits and dashes. Not only digits."
export const portRule = "A port is a number from 1 to 65535."

/** One field, Cancel and the action: every small change to a service. */
function OneField({
  title,
  label,
  initial = "",
  numeric,
  placeholder,
  problemOf,
  preview,
  action,
  pending,
  save,
  onClose,
}: {
  title: string
  label: string
  initial?: string
  numeric?: boolean
  placeholder?: string
  problemOf: (value: string) => string | undefined
  preview?: (value: string) => string | undefined
  action: string
  pending: string
  save: (value: string) => Promise<string | void>
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const [draft, setDraft] = useState(initial)
  const value = draft.trim()
  const problem = value ? problemOf(value) : undefined
  const ready = value && value !== initial && !problem
  const run = useMutation({
    mutationFn: () => save(value),
    onSuccess: async (done) => {
      if (done) {
        await queryClient.invalidateQueries({ queryKey: ["services"] })
        toast.success(done)
      }
      onClose()
    },
  })
  const hint = ready ? preview?.(value) : undefined
  return (
    <Dialog open onOpenChange={(next) => !next && !run.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (ready && !run.isPending) run.mutate()
          }}
        >
          <Field data-invalid={Boolean(problem) || run.isError} className="gap-1.5">
            <FieldLabel htmlFor="service-field">{label}</FieldLabel>
            <Input
              id="service-field"
              autoFocus
              inputMode={numeric ? "numeric" : undefined}
              placeholder={placeholder}
              value={draft}
              onChange={(event) => {
                run.reset()
                setDraft(cleanInput(event.target))
              }}
              aria-invalid={Boolean(problem) || run.isError}
              autoCapitalize="none"
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
            />
            {problem || run.isError ? (
              <FieldError>{problem ?? <ErrorMessage error={run.error} />}</FieldError>
            ) : (
              hint && <span className="truncate font-mono text-xs text-muted-foreground">{hint}</span>
            )}
          </Field>
          <DialogFooter>
            <Button type="button" variant="outline" size="lg" onClick={onClose} disabled={run.isPending}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={!ready || run.isPending}>
              {run.isPending ? pending : action}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

type Props = { service: Service; onClose: () => void }

export function RenameDialog({ service, onClose }: Props) {
  const ws = useWorkspace()?.id ?? ""
  return (
    <OneField
      title={`Rename ${service.name}`}
      label="Name"
      initial={service.name}
      problemOf={(name) => (serviceNamePattern.test(name) ? undefined : nameRule)}
      preview={(name) => readableName(service.fqdn.replace(service.name, name))}
      action="Rename"
      pending="Renaming…"
      save={async (name) => `Renamed to ${(await renameService(ws, service.id, name)).name}`}
      onClose={onClose}
    />
  )
}

export function ChangePortDialog({ service, onClose }: Props) {
  const ws = useWorkspace()?.id ?? ""
  return (
    <OneField
      title={`Change the port of ${service.name}`}
      label="Port"
      numeric
      initial={String(service.port)}
      problemOf={(port) => (validPort(Number(port)) ? undefined : portRule)}
      action="Save"
      pending="Saving…"
      save={async (port) => `${service.name} now opens port ${(await changePort(ws, service, Number(port))).port}`}
      onClose={onClose}
    />
  )
}

/** Any port of a host opens in a browser; the listed ports only decide which ones other apps can connect to. */
export function OpenPortDialog({ service, onClose }: Props) {
  return (
    <OneField
      title={`Open ${service.name} on a port`}
      label="Port"
      numeric
      placeholder="8096"
      problemOf={(port) => (validPort(Number(port)) ? undefined : portRule)}
      preview={(port) => openPortUrl(service, Number(port))}
      action="Open"
      pending="Opening…"
      save={async (port) => void window.open(openPortUrl(service, Number(port)), "_blank", "noopener")}
      onClose={onClose}
    />
  )
}
