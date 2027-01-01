"use client"

import { useMutation } from "@tanstack/react-query"
import { Button } from "@/components/button"
import { Failed } from "@/components/error-reference"

// On its own so that a sign-in page loads these buttons and not the forms of the one-time links.

/** The ways in beside the password: `passkey`'s button and "Continue with …" for each provider; nothing without any. `start` leaves for the provider's page, `or` says that a password stands above. */
export function ProviderButtons({
  providers,
  start,
  passkey,
  or,
}: {
  providers: { provider_id: string; name: string }[]
  start: (id: string) => Promise<void>
  passkey?: React.ReactNode
  or?: boolean
}) {
  const leave = useMutation({ mutationFn: start })
  if (!providers.length && !passkey) return null
  return (
    <div className="flex flex-col gap-2">
      {or && (
        <div className="mb-2 flex items-center gap-2.5 text-xs text-muted-foreground before:h-px before:flex-1 before:bg-border after:h-px after:flex-1 after:bg-border">
          or
        </div>
      )}
      {passkey}
      {providers.map((provider) => (
        <Button
          key={provider.provider_id}
          type="button"
          variant="outline"
          size="lg"
          disabled={leave.isPending}
          onClick={() => leave.mutate(provider.provider_id)}
        >
          Continue with {provider.name}
        </Button>
      ))}
      <Failed error={leave.error} />
    </div>
  )
}
