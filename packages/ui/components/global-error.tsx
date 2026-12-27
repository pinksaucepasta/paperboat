"use client"

import { useEffect } from "react"
import { errorReference } from "@/lib/error-reference"
import { mintsFindableReference, reportShownError } from "@/lib/sentry-report"

/** The root layout itself crashed: no theme or components are available, so the page is plain. Try again loads the page anew: a file that was missing is asked for again. */
export function GlobalError({ error }: { error: Error & { digest?: string } }) {
  const reference = mintsFindableReference(error) ? errorReference(error) : undefined
  useEffect(() => reportShownError(error), [error])
  return (
    <html lang="en">
      <body
        style={{
          fontFamily: "system-ui, sans-serif",
          display: "grid",
          placeItems: "center",
          minHeight: "100vh",
          margin: 0,
        }}
      >
        <div style={{ textAlign: "center", maxWidth: 420, padding: 16 }}>
          <h1 style={{ fontSize: 18, fontWeight: 500 }}>Paperboat couldn’t load</h1>
          <p style={{ fontSize: 14, color: "#666" }}>
            Reload the page to try again.
            {reference ? " If it keeps happening, share the reference below with support." : ""}
          </p>
          <button onClick={() => window.location.reload()} style={{ padding: "6px 14px", marginBottom: 12 }}>
            Retry
          </button>
          {reference && (
            <p style={{ fontSize: 12, color: "#666" }}>
              Reference: <code>{reference}</code>
            </p>
          )}
        </div>
      </body>
    </html>
  )
}
