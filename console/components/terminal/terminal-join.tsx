"use client"

import { CircleNotchIcon } from "@phosphor-icons/react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { teamSignInPath, teamToSignIn } from "@/lib/api-error"
import { useRouter } from "next/navigation"
import { useEffect, useState } from "react"
import { ApiError, type Me } from "@/lib/api"
import { browserSessionQuery, guestApi, terminalRefreshMs, type BrowserSession } from "@/lib/terminal/queries"
import { terminalCloseCodes } from "@/lib/terminal/close-codes"
import { Email } from "@/components/email"
import { Frame, TerminalRoom, TopBar } from "@/components/terminal/terminal-page"
import { Button } from "@/components/button"
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { ErrorMessage } from "@/components/error-reference"
import { TextButton } from "@/components/text-button"

/** This tab was in the terminal as a guest. The server tells nobody whether a terminal exists, so only the tab knows. */
const joined = (id: string) => `pb-terminal-joined:${id}`

function wasJoined(id: string) {
  try {
    return sessionStorage.getItem(joined(id)) !== null
  } catch {
    return false
  }
}

/**
 * `/terminal/{id}`, the link a terminal is shared by. People with access through their account
 * go straight to the terminal. Anyone else signs in, or enters the join code and a name and joins
 * as a guest, with or without an account. A link sent with a code (`withCode`) asks for it first.
 */
export function TerminalJoin({ id, withCode }: { id: string; withCode: boolean }) {
  const router = useRouter()
  // Joined guests keep the session fresh here (they can't read the account-only endpoints).
  const access = useQuery({
    ...browserSessionQuery(id),
    refetchInterval: (query) => (query.state.data ? terminalRefreshMs : false),
  })
  const account = access.data?.access_method === "account"

  useEffect(() => {
    if (account) router.replace(`/terminals/${encodeURIComponent(id)}`)
  }, [account, id, router])
  const guest = access.data?.access_method === "code"
  useEffect(() => {
    if (!guest) return
    try {
      sessionStorage.setItem(joined(id), "")
    } catch {
      // Blocked storage: a reload after the end shows the join page.
    }
  }, [guest, id])

  // Who is signed in, if anyone; a 401 here is just "nobody", not a reason to send them to sign in.
  const me = useQuery({
    queryKey: ["terminal-join", "me"],
    queryFn: ({ signal }) => guestApi<Me>("me", { signal }),
    retry: false,
    enabled: access.isError,
  })
  const [askCode, setAskCode] = useState<boolean>()

  if (access.data?.access_method === "code") return <TerminalRoom session={access.data.session} guest />
  if (access.isPending || account || me.isPending) {
    return (
      <Frame>
        <TopBar />
        <main className="flex flex-1 items-center justify-center">
          <CircleNotchIcon className="size-5 animate-spin text-muted-foreground" />
        </main>
      </Frame>
    )
  }
  const signedIn = me.data
  const ssoDue = access.error instanceof ApiError && access.error.code === "team_sso_required"
  const ended = !ssoDue && access.error instanceof ApiError && access.error.status === 404 && wasJoined(id)
  const signInAt = ssoDue ? companyHref(id, teamToSignIn(access.error)) : signInHref(id)
  if (!(askCode ?? (withCode && !ended)))
    return (
      <NoAccess signInAt={signInAt} signedIn={signedIn} ssoDue={ssoDue} ended={ended} onCode={() => setAskCode(true)} />
    )
  return <JoinForm id={id} signInAt={signInAt} signedIn={signedIn} ssoDue={ssoDue} />
}

const signInHref = (id: string) => `/auth/sign-in?return_to=${encodeURIComponent(`/terminal/${id}`)}`

/** The team's own sign-in page, or signing in anew when the server names no team. */
const companyHref = (id: string, team?: string) =>
  team ? teamSignInPath(team, `/terminal/${id}`) : `/auth/switch?return_to=${encodeURIComponent(`/terminal/${id}`)}`

/** A plain link: the terminal is shared with particular people, so signing in comes first. */
function NoAccess({
  signInAt,
  signedIn,
  ssoDue,
  ended,
  onCode,
}: {
  signInAt: string
  signedIn?: Me
  ssoDue: boolean
  /** This tab was in it as a guest and is not any more. */
  ended: boolean
  onCode: () => void
}) {
  return (
    <Frame>
      <TopBar />
      <main className="flex flex-1 items-center justify-center p-6">
        <div className="flex w-full max-w-sm flex-col gap-5">
          <div className="flex flex-col gap-1.5">
            <h1 className="text-xl font-semibold">
              {ended
                ? "Terminal unavailable"
                : ssoDue
                  ? "Company sign-in"
                  : signedIn
                    ? "You don’t have access"
                    : "Sign in to open this terminal"}
            </h1>
            <p className="text-sm text-muted-foreground">
              {ended ? (
                terminalCloseCodes.access_ended.message
              ) : ssoDue ? (
                "The team this terminal is shared with needs your company sign-in."
              ) : signedIn ? (
                <>
                  You’re signed in as{" "}
                  <Email value={signedIn.email} revealable className="font-medium text-foreground" />. Ask the person
                  who shared it to add this email, or join with a code.
                </>
              ) : (
                "Use the account the terminal was shared with."
              )}
            </p>
          </div>
          {signedIn && !ssoDue ? (
            <Button size="lg" onClick={onCode}>
              Join with a code
            </Button>
          ) : (
            <>
              <Button size="lg" render={<a href={signInAt} />} nativeButton={false}>
                Sign in
              </Button>
              <p className="text-center text-sm text-muted-foreground">
                Have a join code?{" "}
                <TextButton className="font-medium text-foreground underline-offset-4 hover:underline" onClick={onCode}>
                  Enter it
                </TextButton>
              </p>
            </>
          )}
        </div>
      </main>
    </Frame>
  )
}

function JoinForm({
  id,
  signInAt,
  signedIn,
  ssoDue,
}: {
  id: string
  signInAt: string
  signedIn?: Me
  ssoDue: boolean
}) {
  const queryClient = useQueryClient()
  const [code, setCode] = useState("")
  // The server takes the account's name, unless it is an address.
  const accountName = signedIn?.display_name.includes("@") ? "" : (signedIn?.display_name.trim() ?? "")
  const [name, setName] = useState(accountName)
  const join = useMutation({
    mutationFn: () =>
      guestApi<BrowserSession>(`terminal-sessions/${encodeURIComponent(id)}/code-join`, {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ code: code.trim(), display_name: name.trim() }),
      }),
    onSuccess: (joined) => queryClient.setQueryData(browserSessionQuery(id).queryKey, joined),
    onError: () => setCode(""),
  })
  const problem =
    join.error instanceof ApiError && (join.error.status === 429 || join.error.code === "terminal_guest_capacity") ? (
      <ErrorMessage error={join.error} />
    ) : join.isError ? (
      <ErrorMessage
        error={join.error}
        message="That code didn’t work. Codes expire or get replaced — ask for a new one."
      />
    ) : (
      ""
    )

  return (
    <Frame>
      <TopBar />
      <main className="flex flex-1 items-center justify-center p-6">
        <form
          className="flex w-full max-w-sm flex-col gap-5"
          onSubmit={(event) => {
            event.preventDefault()
            if (code.trim() && name.trim()) join.mutate()
          }}
        >
          <div className="flex flex-col gap-1.5">
            <h1 className="text-xl font-semibold">Join a terminal</h1>
            <p className="text-sm text-muted-foreground">
              {ssoDue ? (
                "Enter the code you were sent to join as a guest."
              ) : signedIn ? (
                <>
                  Enter the code you were sent. You’ll join as a guest{accountName && `, shown as ${accountName}`},
                  since <Email value={signedIn.email} revealable /> isn’t on this terminal.
                </>
              ) : (
                "Enter the code you were sent. No account needed."
              )}
            </p>
          </div>
          <Field className="gap-1.5">
            <FieldLabel htmlFor="join-code">Code</FieldLabel>
            <Input
              id="join-code"
              autoFocus
              value={code}
              onChange={(event) => setCode(event.target.value)}
              autoComplete="off"
              spellCheck={false}
              maxLength={128}
              disabled={join.isPending}
              className="font-mono tracking-widest"
            />
          </Field>
          {!accountName && (
            <Field className="gap-1.5">
              <FieldLabel htmlFor="join-name">Your name</FieldLabel>
              <Input
                id="join-name"
                value={name}
                onChange={(event) => setName(event.target.value)}
                autoComplete="name"
                maxLength={64}
                disabled={join.isPending}
              />
              <FieldDescription>Shown to the people in the terminal.</FieldDescription>
            </Field>
          )}
          {problem && (
            <p role="alert" className="text-sm text-destructive">
              {problem}
            </p>
          )}
          <Button type="submit" size="lg" disabled={join.isPending || !code.trim() || !name.trim()}>
            {join.isPending ? "Joining…" : "Join"}
          </Button>
          {(ssoDue || !signedIn) && (
            <p className="text-center text-sm text-muted-foreground">
              {ssoDue ? "It’s shared with your team." : "Was it shared with your email?"}{" "}
              <a className="font-medium text-foreground underline-offset-4 hover:underline" href={signInAt}>
                {ssoDue ? "Sign in" : "Sign in instead"}
              </a>
            </p>
          )}
        </form>
      </main>
    </Frame>
  )
}
