"use client"

import { useMutation, useQuery } from "@tanstack/react-query"
import dynamic from "next/dynamic"
import { useRouter, useSearchParams } from "next/navigation"
import { useEffect, useState } from "react"
import { Button } from "@/components/button"
import { Failed } from "@/components/error-reference"
import { TextField } from "@/components/fields"
import { LoadError } from "@/components/load-error"
import { NewPassword } from "@/components/new-password"
import { ProviderButtons } from "@/components/provider-buttons"
import { SignInCard, SignInSkeleton } from "@/components/sign-in-card"
import { ForgotPassword, PasswordForm } from "@/components/sign-in-form"
import { api, post, type Data, type MfaState, type Operator } from "@/lib/api"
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

type View = "sign_in" | "forgot" | "invited" | "verify" | "enroll"
type Session = { mfa: MfaState }
type Invitation = { token: string; email: string }

const titles: Record<View, string> = {
  sign_in: "Sign in",
  forgot: "Forgot password",
  invited: "Welcome",
  verify: "Second factor",
  enroll: "Set up a second factor",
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
    const me = await api<Operator>("/v1/operator/me").catch(() => undefined)
    if (me) accept(me)
  }

  function accept({ mfa }: Session) {
    if (mfa === "verified") router.replace(returnTo)
    else setView(mfa)
  }

  return (
    <SignInCard admin title={titles[view]}>
      {view === "invited" && invited ? (
        <InvitedForm invitation={invited} onDone={accept} />
      ) : view === "verify" ? (
        <SecondFactorForm
          verify={(code) => post("/v1/operator/mfa/verify", { code })}
          onVerified={() => router.replace(returnTo)}
          startAgain={async () => {
            await post("/v1/operator/logout").catch(() => {})
            window.location.reload()
          }}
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
        />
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
      <ProviderButtons providers={options.data?.providers ?? []} start={startProvider} or={password} />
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
}: {
  invitation: Invitation
  onDone: (session: Session) => void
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
    </form>
  )
}
