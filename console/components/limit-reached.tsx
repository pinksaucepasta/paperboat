import Link from "next/link"
import { ApiError } from "@/lib/api"
import { Button } from "@/components/button"
import { ErrorMessage } from "@/components/error-reference"

const limitCodes = new Set([
  "machine_limit_reached",
  "tunnel_limit_reached",
  "browser_terminal_limit_reached",
  "raw_tunnels_limit_reached",
  "tunnel_names_limit_reached",
])

export const isLimitReached = (error: unknown): error is ApiError =>
  error instanceof ApiError && limitCodes.has(error.code)

/** Where Upgrade goes: the server's billing_url when it sends one, else the console's Billing page. */
function upgradeHref(error: ApiError) {
  const url = (error.details as { billing_url?: unknown } | undefined)?.billing_url
  return typeof url === "string" && url ? url : "/billing"
}

/** A plan limit was hit: the server's sentence, then what the person can do about it. */
export function LimitReached({ error, removeMachines }: { error: ApiError; removeMachines?: boolean }) {
  // A server without billing has nothing to buy.
  const sold = (error.details as { plan?: unknown } | undefined)?.plan !== "none"
  return (
    <div className="flex flex-col gap-2" role="alert">
      <p className="text-sm text-destructive">
        <ErrorMessage error={error} />
      </p>
      <div className="flex gap-2">
        {removeMachines && (
          <Button variant="outline" nativeButton={false} render={<Link href="/" />}>
            Remove machines
          </Button>
        )}
        {error.code === "raw_tunnels_limit_reached" && sold && (
          // Workspaces on their own edge have no limit on TCP and UDP tunnels.
          <Button variant="outline" nativeButton={false} render={<Link href="/network/regions" />}>
            Use your own edge
          </Button>
        )}
        {sold && (
          <Button nativeButton={false} render={<a href={upgradeHref(error)} />}>
            Upgrade
          </Button>
        )}
      </div>
    </div>
  )
}
