"use client"

import { useMutation, useQuery } from "@tanstack/react-query"
import { useSearchParams } from "next/navigation"
import { useState } from "react"
import { accountCall, signInOptionsQuery, startProvider, type SignInOptions, type SignInResult } from "@/lib/accounts"
import { usePasskeysWork, type RequestOptions } from "@/lib/passkeys"
import { safeReturnPath } from "@/lib/return-path"
import { AfterSignIn, useSignInResult } from "@/components/accounts/after-sign-in"
import { Failed } from "@/components/error-reference"
import { TextField } from "@/components/fields"
import { NewPassword } from "@/components/new-password"
import { PasskeyButton } from "@/components/passkey-sign-in"
import { ProviderButtons } from "@/components/provider-buttons"
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/button"
import { SignInCard, SignInSkeleton } from "@/components/sign-in-card"
import { BackToSignIn, ForgotPassword, PasswordForm } from "@/components/sign-in-form"
import { TextButton } from "@/components/text-button"

type View = "sign_in" | "sign_up" | "forgot"

/** The sign-in page of a server with its own accounts: password, providers, a new account or a forgotten password. */
export function SignIn() {
  const params = useSearchParams()
  const returnTo = safeReturnPath(params.get("return_to")) ?? "/"
  // Back from a provider whose email already has an account.
  const connecting = params.get("connect") === "1"
  const options = useQuery(signInOptionsQuery)
  const [view, setView] = useState<View>("sign_in")
  const [email, setEmail] = useState("")
  const { pending, accept } = useSignInResult(returnTo)

  if (pending) return <AfterSignIn result={pending} accept={accept} returnTo={returnTo} />
  const title = { sign_in: "Sign in", sign_up: "Create account", forgot: "Forgot password" }[view]
  return (
    <SignInCard title={title}>
      {connecting && view === "sign_in" && (
        <p className="text-sm text-muted-foreground">
          This email has an account. Sign in with its password, then connect the provider under Account.
        </p>
      )}
      {options.isError ? (
        <LoadError what="the sign-in page" error={options.error} retry={() => options.refetch()} />
      ) : !options.data ? (
        <SignInSkeleton />
      ) : view === "sign_in" ? (
        <SignInForm
          options={options.data}
          email={email}
          setEmail={setEmail}
          accept={accept}
          returnTo={returnTo}
          go={setView}
        />
      ) : view === "sign_up" ? (
        <SignUpForm email={email} setEmail={setEmail} accept={accept} go={setView} />
      ) : (
        <ForgotPassword
          mail={options.data.mail}
          email={email}
          setEmail={setEmail}
          ask={() => accountCall("POST", "password/forgot", { email })}
          back={() => setView("sign_in")}
        />
      )}
    </SignInCard>
  )
}

type FormProps = { email: string; setEmail: (email: string) => void; go: (view: View) => void }

function SignInForm({
  options,
  email,
  setEmail,
  accept,
  returnTo,
  go,
}: FormProps & { options: SignInOptions; accept: (result: SignInResult) => void; returnTo: string }) {
  const passkeys = usePasskeysWork() && options.passkeys
  return (
    <div className="flex flex-col gap-4">
      {options.password && (
        <PasswordForm
          email={email}
          setEmail={setEmail}
          signIn={(password) => accountCall<SignInResult>("POST", "password/sign-in", { email, password })}
          onSignedIn={accept}
          forgot={() => go("forgot")}
        />
      )}
      <ProviderButtons
        providers={options.providers}
        start={(id) => startProvider(id, "sign_in", returnTo)}
        passkey={
          passkeys && (
            <PasskeyButton
              start={() => accountCall<RequestOptions>("POST", "passkeys/sign-in/start")}
              finish={(credential) => accountCall<SignInResult>("POST", "passkeys/sign-in", { credential })}
              onSignedIn={accept}
            />
          )
        }
        or={options.password}
      />
      {options.password && options.registrations !== "off" && (
        <TextButton className="self-center text-sm font-medium hover:underline" onClick={() => go("sign_up")}>
          Create account
        </TextButton>
      )}
    </div>
  )
}

function SignUpForm({ email, setEmail, accept, go }: FormProps & { accept: (result: SignInResult) => void }) {
  const [name, setName] = useState("")
  const [password, setPassword] = useState("")
  const signUp = useMutation({
    mutationFn: () => accountCall<SignInResult>("POST", "password/sign-up", { email, name: name.trim(), password }),
    onSuccess: accept,
  })
  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault()
        signUp.mutate()
      }}
    >
      <TextField label="Name" autoComplete="name" required maxLength={64} autoFocus value={name} onChange={setName} />
      <TextField label="Email" type="email" autoComplete="username" required value={email} onChange={setEmail} />
      <NewPassword value={password} onChange={setPassword} />
      <Failed error={signUp.error} />
      <Button type="submit" size="lg" disabled={signUp.isPending}>
        {signUp.isPending ? "Creating account…" : "Create account"}
      </Button>
      <BackToSignIn onClick={() => go("sign_in")} />
    </form>
  )
}
