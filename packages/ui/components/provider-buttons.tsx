"use client"

import { useMutation } from "@tanstack/react-query"
import { Button } from "@/components/button"
import { Failed } from "@/components/error-reference"

// On its own so that a sign-in page loads these buttons and not the forms of the one-time links.

/** "Continue with …" for each sign-in provider; nothing without any. `start` leaves for the provider's page. */
export function ProviderButtons({
  providers,
  start,
}: {
  providers: { provider_id: string; name: string }[]
  start: (id: string) => Promise<void>
}) {
  const leave = useMutation({ mutationFn: start })
  if (!providers.length) return null
  return (
    <div className="flex flex-col gap-2 border-divider not-first:border-t not-first:pt-4">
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
