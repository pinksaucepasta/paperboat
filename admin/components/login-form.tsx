"use client"

import { useQuery } from "@tanstack/react-query"
import dynamic from "next/dynamic"
import { useRouter, useSearchParams } from "next/navigation"
import { useEffect, useState } from "react"
import { Button } from "@/components/button"
import { Input } from "@/components/input"
import { Label } from "@/components/ui/label"
import { ErrorReference } from "@/components/error-reference"
import { ApiError, api, post, type Data, type MfaState, type Operator } from "@/lib/api"
import { orReload } from "@/lib/load-later"
import { providerPage } from "@/lib/provider-page"
import { Logo } from "@/components/logo"
import { ProviderButtons } from "@/components/provider-buttons"

// The second factor's parts (code boxes, QR code, recovery codes) load when its step is reached, not with the page.
const CodeField = dynamic(orReload(() => import("@/components/code-field").then((m) => m.CodeField)))
const AuthenticatorCode = dynamic(
  orReload(() => import("@/components/authenticator-code").then((m) => m.AuthenticatorCode)),
)
const OneTimeSecret = dynamic(orReload(() => import("@/components/one-time-secret").then((m) => m.OneTimeSecret)))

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

type Step = "email" | "password" | "setup_password" | "invited" | "verify" | "enroll" | "codes"
type Enrollment = { secret: string; otpauth_uri: string }

/** What an invitation link carries after its #, which browsers send to no server (components/settings/operators.tsx). */
function invitation() {
  const params = new URLSearchParams(window.location.hash.slice(1))
  const token = params.get("invite")
  const email = params.get("email")
  return token && email ? { token, email } : undefined
}

/**
 * Operator sign-in: email, password (chosen first by an invited operator, and by the very first one with the server's setup
 * token), then the second factor: a code from the authenticator, or on the first sign-in its set-up and the recovery codes.
 */
export function LoginForm() {
  const router = useRouter()
  const returnTo = safeReturn(useSearchParams().get("return_to"))
  const [step, setStep] = useState<Step>("email")
  const [email, setEmail] = useState("")
  const [name, setName] = useState("")
  const [password, setPassword] = useState("")
  const [code, setCode] = useState("")
  const [token, setToken] = useState("")
  const [enrollment, setEnrollment] = useState<Enrollment>()
  const [recovery, setRecovery] = useState<string[]>([])
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<ApiError | Error>()

  // An invitation comes first; else a reload mid-sign-in keeps its session and resumes at the step it still needs.
  useEffect(() => {
    void arrive()
    // eslint-disable-next-line react-hooks/exhaustive-deps -- once, on arrival
  }, [])

  async function arrive() {
    const invited = invitation()
    const me = invited ? undefined : await api<Operator>("/v1/operator/me").catch(() => undefined)
    if (invited) {
      // The link works once and is a secret: it leaves the address bar and the history.
      window.history.replaceState(null, "", window.location.pathname)
      setEmail(invited.email)
      setToken(invited.token)
      setStep("invited")
    } else if (me?.mfa === "verified") router.replace(returnTo)
    else if (me) {
      setEmail(me.email)
      await startMfa(me.mfa)
    }
  }

  async function startMfa(state: MfaState) {
    if (state === "verify") return setStep("verify")
    setEnrollment(await post<Enrollment>("/v1/operator/mfa/enroll"))
    setStep("enroll")
  }

  const choosing = step === "setup_password" || step === "invited"
  async function submit(event: React.FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(undefined)
    try {
      if (step === "email") {
        const answer = await post<{ next: "password" | "setup_password" }>("/v1/operator/email", { email })
        setStep(answer.next)
      } else if (step === "password" || choosing) {
        const session = await post<{ mfa: MfaState }>(
          step === "password" ? "/v1/operator/login" : "/v1/operator/setup",
          choosing ? { email, token: token.trim(), password, name } : { email, password },
        )
        setPassword("")
        setToken("")
        await startMfa(session.mfa)
      } else if (step === "verify") {
        await post("/v1/operator/mfa/verify", { code })
        router.replace(returnTo)
      } else if (step === "enroll") {
        const done = await post<{ recovery_codes: string[] }>("/v1/operator/mfa/enroll/confirm", { code })
        setRecovery(done.recovery_codes)
        setStep("codes")
      }
      setCode("")
    } catch (e) {
      setError(e as Error)
    } finally {
      setBusy(false)
    }
  }

  const credentials = step === "email" || step === "password" || choosing
  return (
    <form onSubmit={submit} className="flex w-full max-w-sm flex-col gap-4" data-login-step={step}>
      <div className="flex flex-col gap-6">
        <div className="flex items-center gap-3">
          <Logo className="h-[18px]" />
          <span className="font-heading text-[18px] leading-none font-semibold tracking-[-0.025em]">paperboat</span>
        </div>
        <h1 className="font-heading text-2xl font-semibold tracking-tight">
          {step === "invited" ? "Welcome" : "Admin sign-in"}
        </h1>
      </div>
      {credentials && (
        <div className="flex flex-col gap-1.5">
          <Label htmlFor="email">Email</Label>
          <Input
            id="email"
            type="email"
            autoComplete="username"
            required
            value={email}
            disabled={step !== "email" || busy}
            onChange={(e) => setEmail(e.target.value)}
          />
        </div>
      )}
      {step === "setup_password" && (
        <div className="flex flex-col gap-1.5">
          <Label htmlFor="token">Setup token</Label>
          <Input
            id="token"
            autoComplete="off"
            required
            autoFocus
            value={token}
            onChange={(e) => setToken(e.target.value)}
          />
          <span className="text-xs text-muted-foreground">
            You are the first here. Run <code className="font-mono">paperboat-server admin operator-setup-token</code>{" "}
            on the server to see it.
          </span>
        </div>
      )}
      {choosing && (
        <div className="flex flex-col gap-1.5">
          <Label htmlFor="name">Your name</Label>
          <Input
            id="name"
            autoComplete="name"
            required
            maxLength={80}
            autoFocus={step === "invited"}
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
          <span className="text-xs text-muted-foreground">Your colleagues see it.</span>
        </div>
      )}
      {(step === "password" || choosing) && (
        <div className="flex flex-col gap-1.5">
          <Label htmlFor="password">{choosing ? "Choose a password" : "Password"}</Label>
          <Input
            id="password"
            type="password"
            autoComplete={choosing ? "new-password" : "current-password"}
            required
            minLength={choosing ? 12 : undefined}
            autoFocus={step === "password"}
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />
          {choosing && <span className="text-xs text-muted-foreground">12 or more characters.</span>}
        </div>
      )}
      {step === "enroll" && enrollment && (
        <div className="flex flex-col gap-3">
          <p className="text-sm text-balance text-muted-foreground">
            Scan this with an authenticator app, or type the key.
          </p>
          <AuthenticatorCode secret={enrollment.secret} uri={enrollment.otpauth_uri} />
        </div>
      )}
      {(step === "verify" || step === "enroll") && (
        <CodeField recovery={step === "verify"} autoFocus value={code} onChange={setCode} error={error} />
      )}
      {step === "codes" && (
        <div className="flex flex-col gap-2" data-recovery-codes>
          <p className="text-sm text-muted-foreground">
            Save these recovery codes. Each opens the panel once when your authenticator is lost.
          </p>
          <OneTimeSecret
            secrets={[
              {
                value: recovery.join("\n"),
                copyLabel: "Copy the recovery codes",
                file: "paperboat-admin-recovery-codes.txt",
              },
            ]}
            action="Open the panel"
            onDone={() => router.replace(returnTo)}
          />
        </div>
      )}
      {error && (
        <div role="alert" className="flex flex-col gap-1 text-sm text-destructive" data-login-error>
          <span>
            {error instanceof ApiError && error.status === 401 && credentials
              ? "Sign-in failed. Check the email and password."
              : error instanceof ApiError && error.code === "invalid_request" && step === "invited"
                ? "This link no longer works. Ask for a new one."
                : error.message}
          </span>
          <ErrorReference error={error} />
        </div>
      )}
      {step !== "codes" && (
        <Button type="submit" size="lg" disabled={busy}>
          {step === "email"
            ? "Continue"
            : choosing
              ? "Set password and continue"
              : step === "password"
                ? "Continue"
                : step === "enroll"
                  ? "Confirm and finish"
                  : "Sign in"}
        </Button>
      )}
      {(step === "email" || step === "password") && <Providers />}
    </form>
  )
}

/** The sign-in providers an admin connected. A server without any shows nothing. */
function Providers() {
  const options = useQuery({
    queryKey: ["sign-in-options"],
    queryFn: () => api<Data<"/v1/auth/options">>("/v1/auth/options"),
    retry: false,
  })
  const start = async (id: string) => {
    const { url } = await post<{ url: string }>(`/v1/auth/providers/${encodeURIComponent(id)}/start`, {
      purpose: "admin_panel",
    })
    window.location.assign(providerPage(url))
  }
  return <ProviderButtons providers={options.data?.providers ?? []} start={start} />
}
