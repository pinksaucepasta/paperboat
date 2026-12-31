"use client"

import { useMutation, useQuery } from "@tanstack/react-query"
import dynamic from "next/dynamic"
import { useRouter, useSearchParams } from "next/navigation"
import { useEffect, useState } from "react"
import { Button } from "@/components/button"
import { ErrorBlock } from "@/components/error-block"
import { Failed } from "@/components/error-reference"
import { TextField } from "@/components/fields"
import { LoadError } from "@/components/load-error"
import { NewPassword } from "@/components/new-password"
import { PasskeyButton, PasskeyOffer, passkeyOffer } from "@/components/passkey-sign-in"
import { ProviderButtons } from "@/components/provider-buttons"
import { SignInCard, SignInSkeleton } from "@/components/sign-in-card"
import { BackToSignIn, ForgotPassword, PasswordForm } from "@/components/sign-in-form"
import { api, ApiError, post, type Data, type MfaState, type Operator } from "@/lib/api"
import { usePasskeysWork, type AfterSignIn, type CreationOptions, type RequestOptions } from "@/lib/passkeys"
import { orReload } from "@/lib/load-later"
import { providerPage } from "@/lib/provider-page"
import { publicConfig } from "@/lib/runtime-config"

// The second factor's parts (code boxes, QR code, recovery codes) load when its step is reached, not with the page.
const secondFactor = () => import("@/components/second-factor")
const SecondFactorForm = dynamic(orReload(() => secondFactor().then((m) => m.SecondFactorForm)))
const SecondFactorSetup = dynamic(orReload(() => secondFactor().then((m) => m.SecondFactorSetup)))

/** Only an in-panel absolute path may follow sign-in, never another origin. */
function safeReturn(value: string | null): string {
  return value &&
    value.startsWith("/") &&
    !value.startsWith("//") &&
    !/[\\\s]/.test(value) &&
    !value.startsWith("/login")
    ? value
    : "/"
}

type View = "sign_in" | "forgot" | "invited" | "verify" | "enroll" | "offer"
type Session = { mfa: MfaState; passkeys?: AfterSignIn }
type Invitation = { token: string; email: string }

const titles: Record<View, string> = {
  sign_in: "Sign in",
  forgot: "Forgot password",
  invited: "Welcome",
  verify: "Second factor",
  enroll: "Set up a second factor",
  offer: "Add a passkey",
}

/** What the link of an invited operator, or of the very first one, carries after its #, which browsers send to no server. */
function invitation(): Invitation | undefined {
  const params = new URLSearchParams(window.location.hash.slice(1))
  const token = params.get("invite")
  const email = params.get("email")
  return token && email ? { token, email } : undefined
}

/**
 * Operator sign-in, with the steps of the console: email and password, then the authenticator. Every operator needs one, so
 * the first sign-in sets it up. An invited operator, and the very first one, choose the password first.
 */
export function LoginForm() {
  const router = useRouter()
  const returnTo = safeReturn(useSearchParams().get("return_to"))
  const [view, setView] = useState<View>("sign_in")
  const [email, setEmail] = useState("")
  const [invited, setInvited] = useState<Invitation>()
  const [offer, setOffer] = useState<CreationOptions>()
  const [unanswered, setUnanswered] = useState<Error>()

  // An invitation comes first; else a reload mid-sign-in keeps its session and resumes at the step it still needs.
  useEffect(() => {
    void arrive()
    // eslint-disable-next-line react-hooks/exhaustive-deps -- once, on arrival
  }, [])

  async function arrive() {
    const link = invitation()
    if (link) {
      // The link works once and is a secret: it leaves the address bar and the history.
      window.history.replaceState(null, "", window.location.pathname)
      setInvited(link)
      return setView("invited")
    }
    try {
      accept(await api<Operator>("/v1/operator/me"))
      setUnanswered(undefined)
    } catch (error) {
      // Only a 401 says that nobody is signed in; anything else says that signing in would fail too.
      setUnanswered(error instanceof ApiError && error.status === 401 ? undefined : (error as Error))
    }
  }

  async function accept({ mfa, passkeys }: Session) {
    if (mfa !== "verified") return setView(mfa)
    const offered = await passkeyOffer(passkeys)
    if (!offered) return router.replace(returnTo)
    setOffer(offered)
    setView("offer")
  }

  async function startAgain() {
    await post("/v1/operator/logout")
    window.location.reload()
  }

  return (
    <SignInCard admin title={titles[view]}>
      {view === "invited" && invited ? (
        <InvitedForm
          invitation={invited}
          onDone={accept}
          back={() => {
            setEmail(invited.email)
            setView("sign_in")
            void arrive()
          }}
        />
      ) : view === "verify" ? (
        <SecondFactorForm
          verify={(code) => post<Session>("/v1/operator/mfa/verify", { code })}
          onVerified={(session) => accept(session as Session)} // lost by dynamic()
          startAgain={startAgain}
        />
      ) : view === "enroll" ? (
        <SecondFactorSetup
          start={async () => {
            const { secret, otpauth_uri: uri } = await post<{ secret: string; otpauth_uri: string }>(
              "/v1/operator/mfa/enroll",
            )
            return { secret, uri }
          }}
          confirm={(code) => post<{ recovery_codes: string[] }>("/v1/operator/mfa/enroll/confirm", { code })}
          onDone={() => router.replace(returnTo)}
          startAgain={startAgain}
        />
      ) : view === "offer" && offer ? (
        <PasskeyOffer
          options={offer}
          add={(credential) => post("/v1/operator/passkeys", { credential })}
          skip={() => post("/v1/operator/passkey-offer/answer")}
          onDone={() => router.replace(returnTo)}
        />
      ) : view === "sign_in" && unanswered ? (
        <ErrorBlock what="the sign-in page" error={unanswered} retry={arrive} className="py-0" />
      ) : (
        <SignInForm
          email={email}
          setEmail={setEmail}
          forgot={view === "forgot"}
          setForgot={(on) => setView(on ? "forgot" : "sign_in")}
          onSignedIn={accept}
        />
      )}
    </SignInCard>
  )
}

/** Email and password; on a self-hosted server also its sign-in providers and the way to a new password. */
function SignInForm({
  email,
  setEmail,
  forgot,
  setForgot,
  onSignedIn,
}: {
  email: string
  setEmail: (email: string) => void
  forgot: boolean
  setForgot: (on: boolean) => void
  onSignedIn: (session: Session) => void
}) {
  const own = Boolean(publicConfig().selfHosted)
  const options = useQuery({
    queryKey: ["sign-in-options"],
    queryFn: () => api<Data<"/v1/auth/options">>("/v1/auth/options"),
    enabled: own,
  })
  const passkeys = usePasskeysWork()
  if (options.isError)
    return <LoadError what="the sign-in page" error={options.error} retry={() => options.refetch()} />
  if (own && !options.data) return <SignInSkeleton />
  if (forgot && options.data)
    return (
      <ForgotPassword
        mail={options.data.mail}
        email={email}
        setEmail={setEmail}
        ask={() => post("/v1/auth/password/forgot", { email })}
        back={() => setForgot(false)}
      />
    )
  const password = options.data?.password ?? true
  return (
    <div className="flex flex-col gap-4">
      {password && (
        <PasswordForm
          email={email}
          setEmail={setEmail}
          signIn={(password) => post<Session>("/v1/operator/login", { email, password })}
          onSignedIn={onSignedIn}
          forgot={own ? () => setForgot(true) : undefined}
        />
      )}
      <ProviderButtons
        providers={options.data?.providers ?? []}
        start={startProvider}
        passkey={
          passkeys &&
          (options.data?.passkeys ?? true) && (
            <PasskeyButton
              start={() => post<RequestOptions>("/v1/operator/passkeys/sign-in/start")}
              finish={(credential) => post<Session>("/v1/operator/passkeys/sign-in", { credential })}
              onSignedIn={onSignedIn}
            />
          )
        }
        or={password}
      />
    </div>
  )
}

async function startProvider(id: string) {
  const { url } = await post<{ url: string }>(`/v1/auth/providers/${encodeURIComponent(id)}/start`, {
    purpose: "admin_panel",
  })
  window.location.assign(providerPage(url))
}

/** The name and the password of somebody who came by a link. */
function InvitedForm({
  invitation: { token, email },
  onDone,
  back,
}: {
  invitation: Invitation
  onDone: (session: Session) => void
  back: () => void
}) {
  const [name, setName] = useState("")
  const [password, setPassword] = useState("")
  const setUp = useMutation({
    mutationFn: () => post<Session>("/v1/operator/setup", { email, token, password, name }),
    onSuccess: onDone,
  })
  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault()
        setUp.mutate()
      }}
    >
      <TextField label="Email" type="email" autoComplete="username" disabled value={email} onChange={() => {}} />
      <TextField
        label="Your name"
        autoComplete="name"
        required
        maxLength={80}
        autoFocus
        value={name}
        onChange={setName}
        hint="Your colleagues see it."
      />
      <NewPassword label="Choose a password" value={password} onChange={setPassword} />
      <Failed error={setUp.error} />
      <Button type="submit" size="lg" disabled={setUp.isPending}>
        {setUp.isPending ? "Setting password…" : "Set password and continue"}
      </Button>
      {setUp.isError && <BackToSignIn onClick={back} />}
    </form>
  )
}
