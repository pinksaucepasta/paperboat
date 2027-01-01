import { AccountCard } from "@/components/accounts/parts"
import { Button } from "@/components/button"
import { Email } from "@/components/email"

/** The company vouched for somebody who has an account it did not make: they sign in to that one, and come back to `returnTo`. */
export function AccountFirst({
  email,
  open,
  returnTo,
  children,
}: {
  email?: string
  /** Another account is open in this browser. */
  open: boolean
  returnTo: string
  children?: React.ReactNode
}) {
  const back = `return_to=${encodeURIComponent(returnTo)}`
  return (
    <AccountCard title="You already have a Paperboat account">
      {email && (
        <p className="truncate text-sm">
          <Email value={email} revealable signedOut={!open} />
        </p>
      )}
      <p className="text-sm text-muted-foreground">Sign in to it first, then to your company.</p>
      {/* reauth: the hosted page may still hold the company's sign-in, and would come back with it. */}
      <Button
        size="lg"
        nativeButton={false}
        render={<a href={open ? `/auth/switch?${back}` : `/auth/sign-in?reauth=1&${back}`} />}
      >
        Sign in
      </Button>
      {children}
    </AccountCard>
  )
}
