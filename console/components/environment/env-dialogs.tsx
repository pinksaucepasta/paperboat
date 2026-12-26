"use client"

import { EyeIcon, EyeSlashIcon, FileArrowUpIcon } from "@phosphor-icons/react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useRef, useState } from "react"
import { toast } from "sonner"
import { useDebounced } from "@/hooks/use-debounced"
import { validVariableName } from "@/lib/envvault/names"
import { copyTo, inVault, samePlace, savePlace, type Place } from "@/lib/envvault/places"
import { DeliveryPending, readDotenv, type EnvRecord } from "@/lib/envvault/vault"
import { PlaceField, usePlaceChoice } from "@/components/environment/env-place"
import { ErrorMessage } from "@/components/error-reference"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { Textarea } from "@/components/ui/textarea"
import { count } from "@/lib/format"
import { useShellState } from "@/lib/use-shell-state"
import { cn } from "@/lib/utils"

/** A variable in the list: where it is, and the encrypted record a copy starts from (a vault's has none). */
export type Item = { name: string; place: Place; record?: EnvRecord }

/** Every way to change variables. `import` can start with text pasted into the Name field. */
export type EnvDialog =
  | { kind: "add"; name?: string; machine?: string | null }
  | { kind: "import"; text?: string; machine?: string | null }
  | { kind: "change"; item: Item }
  | { kind: "copy"; item: Item }

/**
 * Runs a change, then reloads the list. A change that is saved but still has to reach a machine is a success with a
 * note, not a failure.
 */
export function useEnvChange<T = void>(
  change: (input: T) => Promise<unknown>,
  done: (input: T) => string,
  onDone: () => void,
) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: async (input: T) => {
      try {
        await change(input)
      } catch (error) {
        if (error instanceof DeliveryPending) return error.message
        throw error
      }
    },
    onSuccess: async (waiting, input) => {
      await client.invalidateQueries({ queryKey: ["env-names"] })
      if (waiting) toast.message(waiting)
      else toast.success(done(input))
      onDone()
    },
  })
}

/** A value while it is typed or pasted: hidden until its eye is pressed, over several lines when it has them. */
function SecretField({
  id,
  label,
  value,
  onChange,
  autoFocus,
  className,
  submitOnEnter,
  children,
}: {
  id: string
  label: string
  value: string
  onChange: (value: string) => void
  autoFocus?: boolean
  className?: string
  submitOnEnter?: boolean
  children?: React.ReactNode
}) {
  const [shown, setShown] = useState(false)
  return (
    <Field className="gap-1.5">
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <div className="relative">
        <Textarea
          id={id}
          value={value}
          onChange={(event) => onChange(event.target.value)}
          onKeyDown={(event) => {
            if (!submitOnEnter || event.key !== "Enter" || event.shiftKey || event.nativeEvent.isComposing) return
            event.preventDefault()
            event.currentTarget.form?.requestSubmit()
          }}
          autoFocus={autoFocus}
          autoComplete="off"
          autoCapitalize="off"
          spellCheck={false}
          data-1p-ignore
          data-lpignore="true"
          className={cn(
            "max-h-48 pr-10 font-mono break-all md:text-xs",
            value && !shown && "[-webkit-text-security:disc]",
            className,
          )}
        />
        <Button
          type="button"
          variant="ghost"
          size="icon-lg"
          aria-label={shown ? `Hide ${label.toLowerCase()}` : `Show ${label.toLowerCase()}`}
          aria-pressed={shown}
          className="absolute top-1 right-1 text-muted-foreground hover:text-foreground"
          onClick={() => setShown(!shown)}
        >
          {shown ? <EyeSlashIcon /> : <EyeIcon />}
        </Button>
      </div>
      {children}
    </Field>
  )
}

function Footer({
  pending,
  ready,
  action,
  pendingLabel,
  onClose,
  children,
}: {
  pending: boolean
  ready: boolean
  action: string
  pendingLabel: string
  onClose: () => void
  children?: React.ReactNode
}) {
  return (
    <DialogFooter>
      <Button type="button" variant="outline" size="lg" onClick={onClose} disabled={pending}>
        Cancel
      </Button>
      {children}
      <Button type="submit" size="lg" disabled={!ready || pending}>
        {pending ? pendingLabel : action}
      </Button>
    </DialogFooter>
  )
}

const Failure = ({ error }: { error: Error | null }) =>
  error && (
    <FieldError>
      <ErrorMessage error={error} />
    </FieldError>
  )

/** The open dialog. `items` is what is set now; `place` fixes the place (a vault's page) instead of asking for it. */
export function EnvDialogs({
  dialog,
  items,
  place,
  label,
  onOpen,
  onClose,
}: {
  dialog: EnvDialog | null
  items: Item[]
  place?: Place
  label: (place: Place) => string
  onOpen: (dialog: EnvDialog) => void
  onClose: () => void
}) {
  if (!dialog) return null
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        {dialog.kind === "add" && <Add {...dialog} items={items} fixed={place} onOpen={onOpen} onClose={onClose} />}
        {dialog.kind === "import" && <Import {...dialog} items={items} fixed={place} onClose={onClose} />}
        {dialog.kind === "change" && <Change item={dialog.item} label={label} onClose={onClose} />}
        {dialog.kind === "copy" && <Copy item={dialog.item} items={items} label={label} onClose={onClose} />}
      </DialogContent>
    </Dialog>
  )
}

const Title = ({ children }: { children: React.ReactNode }) => (
  <DialogHeader>
    <DialogTitle className="truncate">{children}</DialogTitle>
  </DialogHeader>
)

type FormProps = { items: Item[]; fixed?: Place; onClose: () => void }

function Add({
  name: initial = "",
  machine,
  items,
  fixed,
  onOpen,
  onClose,
}: FormProps & {
  name?: string
  machine?: string | null
  onOpen: (dialog: EnvDialog) => void
}) {
  const choice = usePlaceChoice({ kind: machine === undefined ? "all" : "machine", machine })
  const place = fixed ?? choice.place
  const [name, setName] = useShellState("environment/env-dialogs.tsx:name", initial)
  const [value, setValue] = useShellState("environment/env-dialogs.tsx:value", "")
  const save = useEnvChange(
    () => savePlace(place!, { values: [{ name, value }] }, choice.windows),
    () => `${name} saved`,
    onClose,
  )
  const valid = validVariableName(name)
  const replaces = place && items.some((item) => item.name === name && samePlace(item.place, place))
  return (
    <>
      <Title>Add variable</Title>
      <form
        className="flex flex-col gap-4"
        onSubmit={(event) => {
          event.preventDefault()
          if (valid && place && !save.isPending) save.mutate()
        }}
      >
        <Field className="gap-1.5" data-invalid={Boolean(name && !valid)}>
          <FieldLabel htmlFor="env-name">Name</FieldLabel>
          <Input
            id="env-name"
            value={name}
            onChange={(event) => setName(event.target.value)}
            onPaste={(event) => {
              // A line of a .env file, or all of it: the import takes it from here.
              const text = event.clipboardData.getData("text")
              if (!text.includes("=")) return
              event.preventDefault()
              onOpen({ kind: "import", text, machine })
            }}
            autoComplete="off"
            autoCapitalize="off"
            spellCheck={false}
            autoFocus={!initial}
            className="font-mono"
          />
          {name && !valid ? (
            <FieldError>
              {/^[A-Za-z_][A-Za-z0-9_]{0,127}$/.test(name)
                ? "This name is reserved."
                : "Use letters, digits and underscores, not starting with a digit. Up to 128."}
            </FieldError>
          ) : (
            replaces && <p className="text-xs text-muted-foreground">Already set there. This replaces its value.</p>
          )}
        </Field>
        <SecretField
          id="env-value"
          label="Value"
          value={value}
          onChange={setValue}
          autoFocus={Boolean(initial)}
          submitOnEnter
        >
          <p className="text-xs text-muted-foreground">Can’t be shown here once it’s saved.</p>
        </SecretField>
        {!fixed && <PlaceField choice={choice} />}
        <Failure error={save.error} />
        <Footer
          pending={save.isPending}
          ready={valid && Boolean(place)}
          action="Save"
          pendingLabel="Saving…"
          onClose={onClose}
        />
      </form>
    </>
  )
}

function Change({ item, label, onClose }: { item: Item; label: (place: Place) => string; onClose: () => void }) {
  const [value, setValue] = useShellState("environment/env-dialogs.tsx:value", "")
  const save = useEnvChange(
    // The name is already there, so no new pair of names can differ only by case.
    () => savePlace(item.place, { values: [{ name: item.name, value }] }, false),
    () => `${item.name} saved`,
    onClose,
  )
  return (
    <>
      <Title>
        Change <span className="font-mono text-base">{item.name}</span>
      </Title>
      <form
        className="flex flex-col gap-4"
        onSubmit={(event) => {
          event.preventDefault()
          if (!save.isPending) save.mutate()
        }}
      >
        <SecretField id="env-value" label="New value" value={value} onChange={setValue} autoFocus submitOnEnter>
          <p className="text-xs text-muted-foreground">
            {inVault(item.place) ? label(item.place) : `Set for ${lowerFirst(label(item.place))}`}. Open terminals keep
            the old value.
          </p>
        </SecretField>
        <Failure error={save.error} />
        <Footer pending={save.isPending} ready action="Save" pendingLabel="Saving…" onClose={onClose} />
      </form>
    </>
  )
}

/** "All your machines" inside a sentence; a machine's or a team's own name keeps its case. */
export const lowerFirst = (label: string) => (label === "All your machines" ? "all your machines" : label)

function Import({
  text: initial = "",
  machine,
  items,
  fixed,
  onClose,
}: FormProps & { text?: string; machine?: string | null }) {
  const choice = usePlaceChoice({ kind: machine === undefined ? "all" : "machine", machine })
  const place = fixed ?? choice.place
  const [text, setText] = useShellState("environment/env-dialogs.tsx:text", initial)
  const file = useRef<HTMLInputElement>(null)
  const settled = useDebounced(text, 200)
  // Never keyed by the text, which would keep it in the query cache: the run counts instead.
  const [read, setRead] = useState<{ text: string; run: number }>({ text: "", run: 0 })
  if (settled !== read.text) setRead({ text: settled, run: read.run + 1 })
  const found = useQuery({
    queryKey: ["env-import", read.run],
    queryFn: () => readDotenv(read.text),
    enabled: read.text.trim() !== "",
    gcTime: 0,
    staleTime: Infinity,
    retry: false,
  })
  const names = (read.text === text && found.data?.names) || []
  const skipped = (read.text === text && found.data?.skipped) || []
  const replaced = names.filter(
    (name) => place && items.some((item) => item.name === name && samePlace(item.place, place)),
  )
  const save = useEnvChange(
    () => savePlace(place!, { text }, choice.windows),
    () => `${count(names.length, "variable", "variables")} saved`,
    onClose,
  )
  return (
    <>
      <Title>Import .env</Title>
      <form
        className="flex flex-col gap-4"
        onSubmit={(event) => {
          event.preventDefault()
          if (names.length && place && !save.isPending) save.mutate()
        }}
      >
        <SecretField id="env-text" label="Contents" value={text} onChange={setText} autoFocus className="min-h-32">
          <input
            ref={file}
            type="file"
            className="hidden"
            aria-label="Choose a .env file"
            onChange={(event) => {
              const chosen = event.target.files?.[0]
              event.target.value = ""
              void chosen?.text().then(setText)
            }}
          />
          <Button type="button" variant="outline" className="self-start" onClick={() => file.current?.click()}>
            <FileArrowUpIcon data-icon="inline-start" /> Choose file
          </Button>
        </SecretField>
        {(names.length > 0 || skipped.length > 0) && (
          <div className="flex flex-col gap-1.5 text-sm" data-import-preview>
            {names.length > 0 && (
              <ul className="max-h-52 divide-y divide-divider overflow-y-auto border-y border-divider">
                {names.map((name) => (
                  <li key={name} className="flex items-center justify-between gap-3 py-1.5">
                    <span className="truncate font-mono text-code">{name}</span>
                    {replaced.includes(name) && (
                      <span className="shrink-0 text-xs text-muted-foreground">Replaces the value</span>
                    )}
                  </li>
                ))}
              </ul>
            )}
            {skipped.length > 0 && (
              <ul className="max-h-24 overflow-y-auto text-xs text-muted-foreground">
                {skipped.map((line) => (
                  <li key={line.line}>
                    Line {line.line} skipped{line.name && ` (${line.name})`}: {line.reason}
                  </li>
                ))}
              </ul>
            )}
          </div>
        )}
        {!fixed && <PlaceField choice={choice} />}
        <Failure error={save.error ?? found.error} />
        <Footer
          pending={save.isPending}
          ready={names.length > 0 && Boolean(place)}
          action={names.length ? `Import ${count(names.length, "variable", "variables")}` : "Import"}
          pendingLabel="Importing…"
          onClose={onClose}
        />
      </form>
    </>
  )
}

function Copy({
  item,
  items,
  label,
  onClose,
}: {
  item: Item
  items: Item[]
  label: (place: Place) => string
  onClose: () => void
}) {
  const fromAll = !inVault(item.place) && item.place.kind === "personal" && !item.place.machine
  const choice = usePlaceChoice({ kind: fromAll ? "machine" : "all" })
  const to = choice.place
  const same = to && samePlace(item.place, to)
  const replaces = to && !same && items.some((other) => other.name === item.name && samePlace(other.place, to))
  const save = useEnvChange<boolean>(
    (move) => copyTo(item, to!, { move, windows: choice.windows }),
    (move) => `${item.name} ${move ? "moved" : "copied"}`,
    onClose,
  )
  const locked = !inVault(item.place) && item.place.kind === "team" && !choice.team?.canWrite
  const ready = Boolean(to) && !same
  return (
    <>
      <Title>
        Copy or move <span className="font-mono text-base">{item.name}</span>
      </Title>
      <form
        className="flex flex-col gap-4"
        onSubmit={(event) => {
          event.preventDefault()
          if (ready && !save.isPending) save.mutate(false)
        }}
      >
        <p className="text-sm text-muted-foreground">Now: {label(item.place)}</p>
        <PlaceField choice={choice} label="To" vaults not={item.place} />
        {same && <p className="text-xs text-muted-foreground">It’s already set there.</p>}
        {replaces && <p className="text-xs text-muted-foreground">Already set there. This replaces its value.</p>}
        <Failure error={save.error} />
        <Footer pending={save.isPending} ready={ready} action="Copy" pendingLabel="Copying…" onClose={onClose}>
          {!locked && (
            <Button
              type="button"
              variant="outline"
              size="lg"
              disabled={!ready || save.isPending}
              onClick={() => save.mutate(true)}
            >
              Move
            </Button>
          )}
        </Footer>
      </form>
    </>
  )
}
