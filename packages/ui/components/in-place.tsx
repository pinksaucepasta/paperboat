"use client"

import { CheckIcon, CircleNotchIcon, PencilSimpleIcon, XIcon } from "@phosphor-icons/react"
import { useMutation } from "@tanstack/react-query"
import { Button } from "@/components/button"
import { ErrorMessage } from "@/components/error-reference"
import { Input } from "@/components/input"
import { PageTitle } from "@/components/page-main"
import { useShellState } from "@/lib/use-shell-state"

/** A field that reads as the text it edits: a faint dashed underline and no box. */
export const inPlaceInput =
  "h-auto w-auto max-w-full min-w-0 rounded-none border-0 border-b border-dashed border-border bg-transparent px-0 py-0 shadow-none focus-visible:border-ring focus-visible:ring-0 aria-invalid:ring-0 dark:bg-transparent"

/** The pencil after a value, on hover, focus and touch. `returned`: the edit just closed, so focus comes back here. */
export function EditPencil({ label, returned, onClick }: { label: string; returned: boolean; onClick: () => void }) {
  return (
    <Button
      variant="ghost"
      size="icon-lg"
      aria-label={label}
      autoFocus={returned}
      onClick={onClick}
      className="text-muted-foreground opacity-0 transition-opacity group-hover/title:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100"
    >
      <PencilSimpleIcon className="size-4" />
    </Button>
  )
}

/** ✓ and ✕ after the field. */
export function InPlaceButtons({
  pending,
  invalid,
  onCancel,
}: {
  pending: boolean
  invalid: boolean
  onCancel: () => void
}) {
  return (
    <>
      <Button type="submit" variant="ghost" size="icon-lg" aria-label="Save" disabled={invalid || pending}>
        {pending ? <CircleNotchIcon className="size-4 animate-spin" /> : <CheckIcon className="size-4" />}
      </Button>
      <Button type="button" variant="ghost" size="icon-lg" aria-label="Cancel" onClick={onCancel} disabled={pending}>
        <XIcon className="size-4" />
      </Button>
    </>
  )
}

/** A record's name as its page's title. Who may rename it does so in the title itself: Enter saves, Escape cancels. */
export function TitleInPlace({
  name,
  canEdit = true,
  icon,
  after,
  capitals,
  maxLength,
  problem,
  save,
}: {
  name: string
  canEdit?: boolean
  icon?: React.ReactNode
  /** Beside the name while it is read, such as a status dot. */
  after?: React.ReactNode
  /** As WithDot: the name is written freely. */
  capitals?: boolean
  maxLength?: number
  problem?: (name: string) => string | undefined
  save: (name: string) => Promise<unknown>
}) {
  // undefined: not edited yet; false: an edit just closed.
  const [editing, setEditing] = useShellState<boolean>("in-place.tsx:editing")
  const props = { name, icon, maxLength, problem, save, onDone: () => setEditing(false) }
  if (editing && canEdit) return <TitleEditor {...props} />
  return (
    <div className="group/title flex min-w-0 items-center gap-1">
      {icon}
      <PageTitle dot={after} capitals={capitals}>
        {name}
      </PageTitle>
      {canEdit && <EditPencil label="Edit name" returned={editing === false} onClick={() => setEditing(true)} />}
    </div>
  )
}

function TitleEditor({
  name: current,
  icon,
  maxLength,
  problem,
  save,
  onDone,
}: Pick<React.ComponentProps<typeof TitleInPlace>, "name" | "icon" | "maxLength" | "problem" | "save"> & {
  onDone: () => void
}) {
  const [name, setName] = useShellState("in-place.tsx:name", current)
  const next = name.trim()
  const wrong = next === current ? undefined : next ? problem?.(next) : "Enter a name."
  const rename = useMutation({ mutationFn: () => save(next), onSuccess: onDone })
  return (
    <form
      className="flex min-w-0 flex-col gap-1"
      onSubmit={(event) => {
        event.preventDefault()
        if (next === current) onDone()
        else if (!wrong && !rename.isPending) rename.mutate()
      }}
      onKeyDown={(event) => event.key === "Escape" && !rename.isPending && onDone()}
    >
      <div className="flex min-w-0 items-center gap-1">
        {icon}
        <Input
          autoFocus
          aria-label="Name"
          value={name}
          maxLength={maxLength}
          onChange={(event) => setName(event.target.value)}
          aria-invalid={Boolean(wrong)}
          size={Math.max(name.length, 4)}
          className={`${inPlaceInput} font-heading text-2xl font-semibold tracking-tight md:text-2xl`}
          autoComplete="off"
          spellCheck={false}
        />
        <InPlaceButtons pending={rename.isPending} invalid={Boolean(wrong)} onCancel={onDone} />
      </div>
      {(wrong || rename.isError) && (
        <p className="text-xs text-destructive">{wrong ?? <ErrorMessage error={rename.error} />}</p>
      )}
    </form>
  )
}
