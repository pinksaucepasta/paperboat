"use client"

import { useMutation, useQuery } from "@tanstack/react-query"
import { useSearchParams } from "next/navigation"
import { useState } from "react"
import { accountCall, signInOptionsQuery, startProvider, type SignInOptions, type SignInResult } from "@/lib/accounts"
import { safeReturnPath } from "@/lib/return-path"
import { AfterSignIn, useSignInResult } from "@/components/accounts/after-sign-in"
import { AccountCard, Failed, NewPassword, TextInput } from "@/components/accounts/parts"
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"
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
    <AccountCard title={title}>
      {connecting && view === "sign_in" && (
        <p className="text-sm text-muted-foreground">
          This email has an account. Sign in with its password, then connect the provider under Account.
        </p>
      )}
      {options.isError ? (
        <LoadError what="the sign-in page" error={options.error} retry={() => options.refetch()} />
      ) : !options.data ? (
        <div className="flex flex-col gap-4">
          <Skeleton className="h-7 w-full" />
          <Skeleton className="h-7 w-full" />
          <Skeleton className="h-8 w-full" />
        </div>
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
        <Forgot mail={options.data.mail} email={email} setEmail={setEmail} go={setView} />
      )}
    </AccountCard>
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
  const [password, setPassword] = useState("")
  const signIn = useMutation({
    mutationFn: () => accountCall<SignInResult>("POST", "password/sign-in", { email, password }),
    onSuccess: accept,
  })
  const provider = useMutation({ mutationFn: (id: string) => startProvider(id, "sign_in", returnTo) })
  return (
    <div className="flex flex-col gap-4">
      {options.password && (
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            signIn.mutate()
          }}
        >
          <TextInput label="Email" type="email" autoComplete="username" required value={email} onChange={setEmail} />
          <TextInput
            label="Password"
            type="password"
            autoComplete="current-password"
            required
            value={password}
            onChange={setPassword}
          />
          <Failed error={signIn.error} />
          <Button type="submit" size="lg" disabled={signIn.isPending}>
            Sign in
          </Button>
        </form>
      )}
      {options.providers.length > 0 && (
        <div className="flex flex-col gap-2 border-divider not-first:border-t not-first:pt-4">
          {options.providers.map((each) => (
            <Button
              key={each.provider_id}
              variant="outline"
              size="lg"
              disabled={provider.isPending}
              onClick={() => provider.mutate(each.provider_id)}
            >
              Continue with {each.name}
            </Button>
          ))}
          <Failed error={provider.error} />
        </div>
      )}
      {(options.password || options.registrations !== "off") && (
        <div className="flex flex-wrap justify-between gap-2 text-sm">
          {options.password && (
            <TextButton
              className="text-muted-foreground hover:text-foreground hover:underline"
              onClick={() => go("forgot")}
            >
              Forgot password?
            </TextButton>
          )}
          {options.password && options.registrations !== "off" && (
            <TextButton className="font-medium hover:underline" onClick={() => go("sign_up")}>
              Create account
            </TextButton>
          )}
        </div>
      )}
    </div>
  )
}

const back = (go: (view: View) => void) => (
  <Button type="button" variant="ghost" size="lg" onClick={() => go("sign_in")}>
    Back to sign-in
  </Button>
)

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
      <TextInput label="Name" autoComplete="name" required maxLength={64} autoFocus value={name} onChange={setName} />
      <TextInput label="Email" type="email" autoComplete="username" required value={email} onChange={setEmail} />
      <NewPassword value={password} onChange={setPassword} />
      <Failed error={signUp.error} />
      <Button type="submit" size="lg" disabled={signUp.isPending}>
        Create account
      </Button>
      {back(go)}
    </form>
  )
}

function Forgot({ mail, email, setEmail, go }: FormProps & { mail: boolean }) {
  const send = useMutation({ mutationFn: () => accountCall("POST", "password/forgot", { email }) })
  if (!mail || send.isSuccess)
    return (
      <div className="flex flex-col gap-4">
        <p className="text-sm text-muted-foreground">
          {mail
            ? "If that address has an account, a link is on its way. It works for 20 minutes."
            : "Ask your admin for a reset link."}
        </p>
        {back(go)}
      </div>
    )
  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault()
        send.mutate()
      }}
    >
      <TextInput
        label="Email"
        type="email"
        autoComplete="username"
        required
        autoFocus
        value={email}
        onChange={setEmail}
      />
      <Failed error={send.error} />
      <Button type="submit" size="lg" disabled={send.isPending}>
        Send link
      </Button>
      {back(go)}
    </form>
  )
}
