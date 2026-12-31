"use client"

import { useState } from "react"
import { here, loadFailure, teamSignInPath, teamToSignIn } from "@/lib/api-error"
import { cn } from "@/lib/utils"
import { Button } from "@/components/button"
import { ErrorReference } from "@/components/error-reference"
import { InPlaceOf } from "@/components/skeletons"

/**
 * A list or page that couldn't load: one muted line and Retry. A refusal (4xx, such as a team that requires SSO or a
 * tunnel that does not exist) shows the server's sentence, without Retry where that cannot help.
 */
export function LoadError({
  what,
  error,
  retry,
  sentence = loadFailure(error).sentence ?? `Couldn’t load ${what}.`,
  final = loadFailure(error).final,
  instead,
  className,
}: {
  what: string
  /** Null while a failed read is being tried again (react-query drops the error for the attempt). */
  error: Error | null
  /** Answers when the try is over; the button waits for it. */
  retry: () => unknown
  /** What failed, when the page can say it better. */
  sentence?: string
  /** Trying again cannot help: the server's own sentence, without Retry. */
  final?: boolean
  /** The placeholders it stands in for: it takes their height, so nothing below moves. */
  instead?: React.ReactNode
  className?: string
}) {
  const [trying, setTrying] = useState(false)
  const team = teamToSignIn(error)
  const again = async () => {
    setTrying(true)
    try {
      await retry()
    } finally {
      setTrying(false)
    }
  }
  const layout = cn(
    "flex flex-col items-center justify-center gap-1 py-12 text-sm text-muted-foreground *:justify-center",
    instead && "py-0",
    className,
  )
  const said = !error ? (
    <div className={layout}>Retrying…</div>
  ) : (
    <div className={layout}>
      {final ? (
        <span className="flex flex-wrap items-center gap-x-3 gap-y-2 text-center">
          {error.message}
          {team && (
            <Button variant="outline" onClick={() => window.location.assign(teamSignInPath(team, here()))}>
              Sign in
            </Button>
          )}
        </span>
      ) : (
        <span className="flex flex-wrap items-center gap-x-3 gap-y-2">
          {sentence}
          <Button variant="outline" disabled={trying} onClick={() => void again()}>
            {trying ? "Retrying…" : "Retry"}
          </Button>
        </span>
      )}
      <ErrorReference error={error} />
    </div>
  )
  return instead ? <InPlaceOf placeholder={instead}>{said}</InPlaceOf> : said
}
