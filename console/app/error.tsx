"use client"

import { Button } from "@/components/button"
import { ErrorReference } from "@/components/error-reference"
import { mintsFindableReference } from "@/lib/sentry-report"

/** A page that crashed while rendering: what happened, Try again, and the reference to send to support. */
export default function RouteError({ error, retry }: { error: Error & { digest?: string }; retry: () => void }) {
  return (
    <div className="flex min-h-[60vh] flex-col items-center justify-center gap-3 px-4 text-center">
      <h1 className="text-lg font-medium">This page couldn’t load</h1>
      <p className="max-w-md text-sm text-muted-foreground">
        Try again
        {mintsFindableReference(error) ? ". If it keeps happening, share the reference below with support." : "."}
      </p>
      <Button variant="outline" onClick={() => retry()}>
        Retry
      </Button>
      <ErrorReference error={error} />
    </div>
  )
}
