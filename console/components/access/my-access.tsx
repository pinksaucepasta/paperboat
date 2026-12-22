"use client"

import { useApiQuery } from "@/lib/api"
import { actionLabels, myAccessQuery, reachableTargets } from "@/lib/policy"
import { ErrorMessage } from "@/components/error-reference"
import { Section } from "@/components/section"
import { Skeleton } from "@/components/ui/skeleton"

/** Access for a member who may not see the policy: what they themselves can reach, and nothing else. */
export function MyAccess({ workspace }: { workspace: string }) {
  const access = useApiQuery(myAccessQuery(workspace))
  return (
    <Section title="What you can reach">
      <p className="py-3 text-sm text-muted-foreground">Owners and admins manage access. Ask one of them for more.</p>
      {access.isError ? (
        <p className="text-sm text-destructive">
          <ErrorMessage error={access.error} />
        </p>
      ) : !access.data ? (
        <Skeleton className="h-40 w-full" />
      ) : access.data.length === 0 ? (
        <p className="border-t border-divider py-3 text-sm">Nothing in this workspace yet.</p>
      ) : (
        <ul className="flex flex-col divide-y divide-divider border-y border-divider" data-my-access>
          {reachableTargets(access.data).map(({ target, actions }) => (
            <li key={target} className="flex min-h-12 flex-wrap items-center gap-x-4 py-2 text-sm">
              <span className="min-w-0 flex-1 basis-48 truncate font-medium">{target}</span>
              <span className="min-w-0 flex-[2] basis-60 text-muted-foreground">
                {actions
                  .map(({ action, ports }) => (actionLabels[action] ?? action) + (ports ? ` (ports ${ports.replaceAll(",", ", ")})` : ""))
                  .join(", ")}
              </span>
            </li>
          ))}
        </ul>
      )}
    </Section>
  )
}
