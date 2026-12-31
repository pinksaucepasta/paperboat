"use client"

import { useEffect, useState } from "react"
import { toast } from "sonner"
import { confirmEmailPath, here, needsConfirmedEmail } from "@/lib/api-error"
import { errorReference, errorText } from "@/lib/error-reference"
import { mintsFindableReference, reportShownError } from "@/lib/sentry-report"
import { Button } from "@/components/button"
import { CopyIcons, useCopy } from "@/components/copy-button"
import { TextButton } from "@/components/text-button"

/** "Reference: support_…" with a Copy button: the id to send to support, shown under what the person cannot solve (mintsFindableReference). */
export function ErrorReference({ error }: { error: unknown }) {
  // The id is minted at first render and kept, so every render of one error shows the same one.
  const [shown] = useState(() => (mintsFindableReference(error) ? errorReference(error) : undefined))
  const { copied, copy } = useCopy(shown ?? "")
  useEffect(() => reportShownError(error), [error])
  if (!shown) return null
  return (
    <span className="mt-1 flex max-w-full items-center gap-x-1.5 text-xs font-normal text-muted-foreground">
      <span className="shrink-0 whitespace-nowrap">Reference:</span>
      <code className="min-w-0 truncate font-mono" title={shown} data-error-reference>
        {shown}
      </code>
      <TextButton
        aria-label={copied ? "Copied" : "Copy reference"}
        className="inline-flex size-5 shrink-0 items-center justify-center rounded-sm outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30"
        onClick={(event) => {
          event.preventDefault()
          event.stopPropagation()
          copy()
        }}
      >
        <CopyIcons copied={copied} className="size-3.5" />
      </TextButton>
    </span>
  )
}

/** An error's sentence (or `message`, when the page words it better) with its reference below. */
export function ErrorMessage({ error, message }: { error: unknown; message?: string }) {
  if (needsConfirmedEmail(error))
    return (
      <span className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <span className="min-w-0">{error.message}</span>
        <Button type="button" variant="outline" onClick={() => window.location.assign(confirmEmailPath(here()))}>
          Sign in
        </Button>
      </span>
    )
  return (
    <>
      {message ?? errorText(error)}
      <ErrorReference error={error} />
    </>
  )
}

/** What went wrong with a form, above its button; nothing without an error. */
export function Failed({ error }: { error: Error | null }) {
  if (!error) return null
  return (
    <p role="alert" className="text-sm text-destructive">
      <ErrorMessage error={error} />
    </p>
  )
}

/** A failure toast: `title`, and under it the error's sentence and reference. */
export function errorToast(title: string, error: unknown) {
  toast.error(title, { description: <ErrorMessage error={error} />, duration: 12_000 })
}

/** A failure toast whose title is the error's own sentence, with the reference below. */
export function errorToastOf(error: unknown) {
  toast.error(errorText(error), { description: <ErrorReference error={error} />, duration: 12_000 })
}
