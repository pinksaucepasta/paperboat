"use client"

import { useMutation, useQuery } from "@tanstack/react-query"
import { Button } from "@/components/button"
import { ErrorMessage } from "@/components/error-reference"
import { api, post, type Data } from "@/lib/api"

// On its own so that the sign-in page loads these buttons and not the forms of the one-time links.

export const Failed = ({ error }: { error: Error | null }) =>
  error && (
    <p role="alert" className="text-sm text-destructive">
      <ErrorMessage error={error} />
    </p>
  )

/** "Continue with …" under the sign-in form, for each provider an admin connected. A server without any shows nothing. */
export function ProviderButtons() {
  const options = useQuery({
    queryKey: ["sign-in-options"],
    queryFn: () => api<Data<"/v1/auth/options">>("/v1/auth/options"),
    retry: false,
  })
  const start = useMutation({
    mutationFn: async (id: string) => {
      const { url } = await post<{ url: string }>(`/v1/auth/providers/${encodeURIComponent(id)}/start`, {
        purpose: "admin_panel",
      })
      const target = new URL(url)
      if (target.protocol !== "https:" && target.protocol !== "http:")
        throw new Error("The provider's address is not a web address.")
      window.location.assign(target.toString())
    },
  })
  if (!options.data?.providers.length) return null
  return (
    <div className="flex flex-col gap-2 border-t border-divider pt-4">
      {options.data.providers.map((provider) => (
        <Button
          key={provider.provider_id}
          type="button"
          variant="outline"
          size="lg"
          disabled={start.isPending}
          onClick={() => start.mutate(provider.provider_id)}
        >
          Continue with {provider.name}
        </Button>
      ))}
      <Failed error={start.error} />
    </div>
  )
}
