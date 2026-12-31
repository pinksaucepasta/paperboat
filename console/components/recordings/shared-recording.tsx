"use client"

import { useEffect, useMemo, useState, useSyncExternalStore } from "react"
import { ApiError } from "@/lib/api"
import { teamSignInPath, teamToSignIn } from "@/lib/api-error"
import { formatBytes } from "@/lib/format"
import { sharedReplay, validSecret, type SharedAbout } from "@/lib/recording-share"
import { formatDuration, recordingMessage, type Cast } from "@/lib/recordings"
import { useRecordingReplay } from "@/lib/recordings-replay"
import { ErrorMessage } from "@/components/error-reference"
import { Logo } from "@/components/logo"
import { Player } from "@/components/recordings/player"
import { useRecordingTitle } from "@/components/recordings/recording-names"
import { Time } from "@/components/time"
import { Button } from "@/components/button"

/** Where a link's secret waits while its visitor signs in: this tab only, and only until they are back. */
const kept = (share: string) => `pb-recording-share:${share}`

function waiting(share: string) {
  try {
    return sessionStorage.getItem(kept(share)) ?? ""
  } catch {
    return ""
  }
}

/** The link's secret, behind the "#": it never leaves the browser. Undefined until the page runs. */
function useSecret(share: string) {
  const secret = useSyncExternalStore(
    (notify) => {
      window.addEventListener("hashchange", notify)
      return () => window.removeEventListener("hashchange", notify)
    },
    () => window.location.hash.slice(1) || waiting(share),
    () => undefined,
  )
  useEffect(() => {
    if (!waiting(share)) return
    // Back from sign-in: it goes back into the address, so a reload still opens the recording, and out of the storage.
    if (!window.location.hash) window.history.replaceState(null, "", `#${waiting(share)}`)
    sessionStorage.removeItem(kept(share))
  }, [share])
  return secret
}

function signIn(share: string, secret: string, where: string) {
  try {
    sessionStorage.setItem(kept(share), secret)
  } catch {
    // Blocked storage: the page asks for the whole link again after sign-in.
  }
  // eslint-disable-next-line @next/next/no-location-assign-relative-destination -- a route handler, not a page
  window.location.assign(`${where}?return_to=${encodeURIComponent(`/r/${share}`)}`)
}

/**
 * /r/<share>#<secret>: one shared recording, for people who may have no account. It shows what the recording is called,
 * when it was made and how long it is, and plays it; nothing else of the account or the machine.
 */
export function SharedRecordingPage({ share }: { share: string }) {
  const secret = useSecret(share)
  return (
    <div className="flex h-svh flex-col">
      <header className="flex h-14 shrink-0 items-center gap-2.5 border-b border-divider px-4 md:px-8">
        <Logo className="h-4" />
        <span className="font-heading text-base leading-none font-medium tracking-[-0.025em]">paperboat</span>
      </header>
      <main className="mx-auto flex min-h-0 w-full max-w-6xl flex-1 flex-col gap-4 overflow-y-auto px-4 pt-4 pb-6 md:px-8 md:py-6">
        {secret === undefined ? null : validSecret(secret) ? (
          <Shared key={secret} share={share} secret={secret} />
        ) : (
          <Notice code="incomplete" title="This link is incomplete">
            Ask for it again, and open all of it.
          </Notice>
        )}
      </main>
    </div>
  )
}

function Shared({ share, secret }: { share: string; secret: string }) {
  const [about, setAbout] = useState<SharedAbout>()
  const [attempt, setAttempt] = useState(0)
  const source = useMemo(() => sharedReplay(share, secret, setAbout), [share, secret])
  const load = useRecordingReplay(source, attempt, true)
  return (
    <>
      {about && <About {...about} cast={load.phase === "ready" ? load.cast : undefined} />}
      {load.phase === "ready" ? (
        <Player cast={load.cast} />
      ) : load.phase === "loading" ? (
        <p className="py-12 text-center text-sm text-muted-foreground" data-shared-recording="loading">
          {load.total
            ? `Loading the recording… ${formatBytes(load.received)} of ${formatBytes(load.total)}`
            : "Opening the recording…"}
        </p>
      ) : (
        <Failed
          error={load.error}
          signIn={(where) => signIn(share, secret, where)}
          retry={() => setAttempt(attempt + 1)}
        />
      )}
    </>
  )
}

function About({ kind, name, started_at, ended_at, cast }: SharedAbout & { cast?: Cast }) {
  const { title } = useRecordingTitle(kind, started_at, { name })
  return (
    <div className="flex flex-col gap-1" data-shared-recording-title>
      <h1 className="min-w-0 truncate text-base font-medium" title={title}>
        {title}
      </h1>
      <p className="flex flex-wrap gap-x-1.5 text-sm text-muted-foreground">
        <Time iso={started_at} />
        <span aria-hidden>·</span>
        <span>{formatDuration(cast?.duration ?? (Date.parse(ended_at) - Date.parse(started_at)) / 1000)}</span>
      </p>
    </div>
  )
}

/** Each answer says what happened and offers the one step that can help. */
function Failed({
  error,
  signIn,
  retry,
}: {
  error: unknown
  /** Goes to a page that takes `return_to`. */
  signIn: (where: string) => void
  retry: () => void
}) {
  const code = error instanceof ApiError ? error.code : ""
  const team = teamToSignIn(error)
  if (code === "recording_share_sign_in")
    return (
      <Notice
        code={code}
        title="Sign in to watch this recording"
        action="Sign in"
        onAction={() => signIn("/auth/sign-in")}
      >
        It was shared with people who sign in.
      </Notice>
    )
  if (code === "team_sso_required")
    return (
      <Notice
        code={code}
        title="Company sign-in"
        action="Sign in"
        onAction={() => signIn(team ? teamSignInPath(team) : "/auth/switch")}
      >
        The team this recording is shared with needs your company sign-in.
      </Notice>
    )
  if (code === "recording_share_not_allowed")
    return (
      <Notice
        code={code}
        title="Not shared with this account"
        action="Use another account"
        onAction={() => signIn("/auth/switch")}
      >
        Sign in with the email address it was shared with, or the one in your team.
      </Notice>
    )
  if (code === "recording_share_ended")
    return (
      <Notice code={code} title="This recording isn’t shared any more">
        Ask whoever sent you the link.
      </Notice>
    )
  if (["machine_unavailable", "connection_failed", "connection_lost"].includes(code))
    return (
      <Notice code={code} title="The recording can’t be loaded right now" action="Retry" onAction={retry}>
        The machine that holds it is offline. Try again later.
      </Notice>
    )
  if (code === "rate_limited" || code === "recording_share_busy")
    return (
      <Notice code={code} title="Many people are watching" action="Retry" onAction={retry}>
        Wait a moment, then try again.
      </Notice>
    )
  return (
    <Notice code={code || "failed"} title="The recording can’t be opened" action="Retry" onAction={retry}>
      <ErrorMessage error={error} message={recordingMessage(error)} />
    </Notice>
  )
}

function Notice({
  code,
  title,
  children,
  action,
  onAction,
}: {
  code: string
  title: string
  children: React.ReactNode
  action?: string
  onAction?: () => void
}) {
  return (
    <div
      className="flex flex-1 flex-col items-center justify-center gap-4 pb-16 text-center"
      data-shared-recording={code}
    >
      <div className="flex flex-col gap-1">
        <h1 className="text-base font-medium text-balance">{title}</h1>
        <p className="text-sm text-muted-foreground">{children}</p>
      </div>
      {action && (
        <Button variant="outline" size="lg" onClick={onAction}>
          {action}
        </Button>
      )}
    </div>
  )
}
