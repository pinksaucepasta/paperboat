"use client"

import { XIcon } from "@phosphor-icons/react"
import { useRef, useState, type ReactNode } from "react"
import { cn } from "@/lib/utils"
import { isViewerEntry } from "@/lib/viewer-access"
import { Button } from "@/components/button"
import { ErrorMessage } from "@/components/error-reference"

/** A change to the list, made to the list as it is when its turn comes. */
export type AccessChange = (entries: string[]) => string[]

/**
 * The one list of who can open something in a browser besides its owner: email addresses and *@domain. Terminal
 * sharing and web tunnels all use it. The server checks every entry again
 * (shared/viewerallow).
 *
 * A list that saves each change to the server at once passes `save` instead of `onChange` and sends one change after the
 * other (a mutation `scope`): the field stays open, and keeps the address until the server has it.
 *
 * `rowAction` adds a control to each entry (terminals: watch or type). `whenEmpty` shows in place of the empty list
 * (terminals: guests joining with a code); tunnels have no guests and pass nothing.
 */
export function AccessList({
  entries,
  onChange,
  save,
  disabled,
  hint,
  rowAction,
  rowNote,
  whenEmpty,
  describe,
}: {
  entries: string[]
  /** The page's own words for a refused save; the server's sentence otherwise. */
  describe?: (error: unknown) => string | null
  disabled: boolean
  hint: string
  rowAction?: (entry: string) => ReactNode
  /** A few words under the entry. */
  rowNote?: (entry: string) => string
  whenEmpty?: ReactNode
} & (
  | { onChange: (entries: string[]) => void; save?: never }
  | { save: (change: AccessChange) => Promise<unknown>; onChange?: never }
)) {
  const apply = (change: AccessChange) => (save ? save(change) : onChange(change(entries)))
  const [refused, setRefused] = useState<{ error: unknown }>()
  const [removing, setRemoving] = useState<string[]>([])
  const remove = (entry: string) => {
    setRefused(undefined)
    const saving = apply((now) => now.filter((other) => other !== entry))
    if (!saving) return
    setRemoving((now) => [...now, entry])
    saving
      .catch((error) => setRefused({ error }))
      .finally(() => setRemoving((now) => now.filter((other) => other !== entry)))
  }
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <EmailField
        disabled={disabled}
        onStart={() => setRefused(undefined)}
        onAdd={(added) => apply((now) => [...now, ...added.filter((entry) => !now.includes(entry))])}
        onRefused={(error) => setRefused({ error })}
      />
      {refused && (
        <p role="alert" className="-mt-2 text-xs text-destructive">
          <ErrorMessage error={refused.error} message={describe?.(refused.error) ?? undefined} />
        </p>
      )}
      <p className="-mt-1 text-xs text-muted-foreground">{hint}</p>
      {entries.length > 0 ? (
        <ul className="-mx-2 flex max-h-56 flex-col overflow-y-auto">
          {entries.map((entry) => (
            <li key={entry} className="flex min-h-10 min-w-0 items-center gap-3 rounded-md px-2 py-1 text-sm">
              <span className="min-w-0 flex-1">
                <span className="block truncate">
                  {entry.startsWith("*@") ? `Everyone at ${entry.slice(2)}` : entry}
                </span>
                {rowNote?.(entry) && (
                  <span className="block truncate text-xs text-muted-foreground">{rowNote(entry)}</span>
                )}
              </span>
              {rowAction?.(entry)}
              <Button
                size="icon-lg"
                variant="ghost"
                aria-label={`Remove ${entry}`}
                className="text-muted-foreground"
                disabled={disabled || removing.includes(entry)}
                onClick={() => remove(entry)}
              >
                <XIcon />
              </Button>
            </li>
          ))}
        </ul>
      ) : (
        whenEmpty
      )}
    </div>
  )
}

/** The addresses in a piece of typed text. */
const addresses = (text: string) =>
  text
    .split(/[\s,;]+/)
    .map((part) => part.trim().toLowerCase())
    .filter(Boolean)

/** Enter, comma, space or Tab adds what's typed (several at once when pasted); the list below shows them. */
function EmailField({
  disabled,
  onStart,
  onAdd,
  onRefused,
}: {
  disabled: boolean
  onStart: () => void
  onAdd: (emails: string[]) => void | Promise<unknown>
  onRefused: (error: unknown) => void
}) {
  const [draft, setDraft] = useState("")
  const [error, setError] = useState("")
  const inputRef = useRef<HTMLInputElement>(null)
  // Sent and not yet answered: the same address is not sent twice.
  const sending = useRef(new Set<string>())
  // What the field held when the server last said no to it.
  const rejected = useRef("")

  const commit = (text: string) => {
    const parts = addresses(text)
    if (!parts.length) {
      setDraft("")
      return
    }
    const bad = parts.find((part) => !isViewerEntry(part))
    if (bad) {
      setDraft(text.trim())
      setError(`“${bad}” isn’t an email. Use name@company.com, or *@company.com for a whole domain.`)
      return
    }
    setError("")
    const added = [...new Set(parts)].filter((part) => !sending.current.has(part))
    if (!added.length) return
    onStart()
    const saving = onAdd(added)
    if (!saving) return setDraft("")
    for (const part of added) sending.current.add(part)
    // It stays in the field until the server has it, selected so that the next address types over it. Selected now,
    // not after the render: a fast typist's next letter must not join this address.
    const kept = added.join(" ")
    if (inputRef.current) {
      inputRef.current.value = kept
      inputRef.current.select()
    }
    setDraft(kept)
    const done = () => added.forEach((part) => sending.current.delete(part))
    saving.then(
      () => {
        done()
        setDraft((now) => (addresses(now).some((part) => added.includes(part)) ? without(now, added) : now))
      },
      (failure) => {
        done()
        // Back into the field, before whatever was typed since.
        setDraft((now) => (rejected.current = [kept, without(now, added)].filter(Boolean).join(" ")))
        onRefused(failure)
      },
    )
  }

  return (
    <div className="flex flex-col gap-1">
      <div
        onClick={() => inputRef.current?.focus()}
        className={cn(
          "flex h-8 w-full cursor-text items-center rounded-md border border-input bg-input/20 px-2.5 text-xs/relaxed transition-colors focus-within:border-ring focus-within:ring-2 focus-within:ring-ring/30 dark:bg-input/30",
          error && "border-destructive",
        )}
      >
        <input
          ref={inputRef}
          value={draft}
          // Read-only, not disabled, while a change saves: the field keeps focus for the next email.
          readOnly={disabled}
          onChange={(event) => {
            const value = event.target.value
            // A separator typed ends an email.
            if (/[\s,;]$/.test(value)) commit(value)
            else {
              setDraft(value)
              if (error) setError("")
              // A refusal stays while more is typed; emptying the field gives the address up.
              if (!value) onStart()
            }
          }}
          onKeyDown={(event) => {
            const unsent = addresses(draft).some((part) => !sending.current.has(part))
            if ((event.key === "Enter" || event.key === "Tab") && unsent) {
              event.preventDefault()
              commit(draft)
            }
          }}
          // Leaving the field does not send a refused address again.
          onBlur={() => draft.trim() && draft !== rejected.current && commit(draft)}
          onPaste={(event) => {
            const text = event.clipboardData.getData("text")
            if (/[\s,;]/.test(text.trim())) {
              event.preventDefault()
              const { value, selectionStart, selectionEnd } = event.currentTarget
              commit(value.slice(0, selectionStart ?? value.length) + text + value.slice(selectionEnd ?? value.length))
            }
          }}
          placeholder="Add people by email"
          aria-label="Add people by email or *@domain"
          autoComplete="off"
          spellCheck={false}
          className="h-full min-w-32 flex-1 bg-transparent outline-none placeholder:text-muted-foreground"
        />
      </div>
      {error && <p className="text-xs text-destructive">{error}</p>}
    </div>
  )
}

const without = (text: string, parts: string[]) =>
  addresses(text)
    .filter((part) => !parts.includes(part))
    .join(" ")
