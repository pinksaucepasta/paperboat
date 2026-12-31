"use client"

import { useMutation } from "@tanstack/react-query"
import { useEffect, useRef, useState } from "react"
import { Button } from "@/components/button"
import { Failed } from "@/components/error-reference"
import {
  askPasskey,
  canOfferPasskey,
  createPasskey,
  signalAccepted,
  signalUnknown,
  type AfterSignIn,
  type CreationOptions,
  type PasskeyAnswer,
  type RequestOptions,
} from "@/lib/passkeys"

// Passkeys on the sign-in page, the same in the console and the admin panel. The app says how it asks its server.

/** The server takes a challenge for 5 minutes, so one that waits in the page is replaced before that. */
const freshMs = 4 * 60_000

/** Waits until the challenge is old and somebody looks at the page. */
const old = (signal: AbortSignal) =>
  new Promise<void>((resolve) => {
    const seen = () => {
      if (!document.hidden) resolve()
    }
    const timer = setTimeout(() => {
      document.addEventListener("visibilitychange", seen, { signal })
      seen()
    }, freshMs)
    signal.addEventListener("abort", () => clearTimeout(timer))
  })

/**
 * "Sign in with a passkey". While it is on the page the browser also suggests passkeys in the email field
 * (autocomplete="username webauthn"); pressing the button ends that first, since a page can ask only once at a time.
 */
export function PasskeyButton<T>({
  start,
  finish,
  onSignedIn,
}: {
  start: () => Promise<RequestOptions>
  finish: (credential: PasskeyAnswer) => Promise<T>
  onSignedIn: (result: T) => void
}) {
  const [round, setRound] = useState(0)
  // The suggestions now asked for: how to end them, and their unused challenge, which the button takes over.
  const waiting = useRef<{ end: () => Promise<void>; ready?: { options: RequestOptions; at: number } }>(undefined)

  const signIn = useMutation({
    mutationFn: async (chosen?: PasskeyAnswer) => {
      const ready = waiting.current?.ready
      await waiting.current?.end()
      // eslint-disable-next-line no-restricted-syntax -- after a click or once on the page, never in a server render
      const fresh = ready && Date.now() - ready.at < freshMs
      const credential = chosen ?? (await askPasskey(fresh ? ready.options : await start()))
      if (!credential) return undefined
      try {
        return { result: await finish(credential) }
      } catch (error) {
        signalUnknown(error, credential.id)
        throw error
      }
    },
    onSuccess: (done) => done && onSignedIn(done.result),
    // Suggestions again, after a closed prompt or a refusal.
    onSettled: (done) => !done && setRound((n) => n + 1),
  })

  useEffect(() => {
    const stop = new AbortController()
    const mine: NonNullable<typeof waiting.current> = {
      end: async () => {
        stop.abort()
        mine.ready = undefined
        await running
      },
    }
    async function suggest() {
      if (!(await PublicKeyCredential.isConditionalMediationAvailable?.())) return
      while (!stop.signal.aborted) {
        const options = await start()
        if (stop.signal.aborted) return
        // eslint-disable-next-line no-restricted-syntax -- after a click or once on the page, never in a server render
        mine.ready = { options, at: Date.now() }
        const turn = new AbortController()
        const end = () => turn.abort()
        stop.signal.addEventListener("abort", end)
        let renew = false
        void old(turn.signal).then(() => {
          renew = true
          turn.abort()
        })
        const chosen = await askPasskey(options, turn.signal)
        turn.abort()
        stop.signal.removeEventListener("abort", end)
        if (chosen) {
          mine.ready = undefined
          if (!stop.signal.aborted) signIn.mutate(chosen)
          return
        }
        if (!renew) return
      }
    }
    // Nobody asked for the suggestions, so nobody is told that there are none; the button says what is wrong.
    const running = suggest().catch(() => {})
    waiting.current = mine
    return () => void mine.end()
    // eslint-disable-next-line react-hooks/exhaustive-deps -- once, and again after each attempt
  }, [round])

  return (
    <>
      <Button
        type="button"
        variant="outline"
        size="lg"
        disabled={signIn.isPending}
        onClick={() => signIn.mutate(undefined)}
      >
        {signIn.isPending ? "Signing in…" : "Sign in with a passkey"}
      </Button>
      <Failed error={signIn.error} />
    </>
  )
}

/**
 * What a finished sign-in does before the app opens: the browser hears which passkeys work, and somebody who may be offered
 * one (once, after the password) gets the options for `PasskeyOffer`.
 */
export async function passkeyOffer(after?: AfterSignIn): Promise<CreationOptions | undefined> {
  if (!after) return undefined
  signalAccepted(after.user_handle, after.accepted)
  return after.offer && (await canOfferPasskey()) ? after.offer : undefined
}

/** A passkey right after the password, or "Not now", which ends the offer for good. */
export function PasskeyOffer({
  options,
  add,
  skip,
  onDone,
}: {
  options: CreationOptions
  add: (credential: PasskeyAnswer) => Promise<unknown>
  skip: () => Promise<unknown>
  onDone: () => void
}) {
  const make = useMutation({
    mutationFn: async () => {
      const made = await createPasskey(options)
      if (made) await add(made)
      return Boolean(made)
    },
    onSuccess: (added) => added && onDone(),
  })
  const leave = useMutation({ mutationFn: skip, onSettled: onDone })
  const busy = make.isPending || leave.isPending
  return (
    <div className="flex flex-col gap-4">
      <p className="text-sm text-balance text-muted-foreground">
        Next time, sign in with your fingerprint, face or PIN.
      </p>
      <Failed error={make.error} />
      <Button size="lg" disabled={busy} onClick={() => make.mutate()}>
        {make.isPending ? "Adding…" : "Add passkey"}
      </Button>
      <Button variant="outline" size="lg" disabled={busy} onClick={() => leave.mutate()}>
        Not now
      </Button>
    </div>
  )
}
