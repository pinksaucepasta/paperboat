"use client"

import { useApiQuery } from "@/lib/api"
import { actionLabels, myAccessQuery, reachableTargets } from "@/lib/policy"
import { ErrorMessage } from "@/components/error-reference"
import { useKeptRows } from "@/components/kept"
import { TextSkeleton } from "@/components/skeletons"
import { useCount } from "@/lib/last-count"

const line = "flex min-h-12 flex-wrap items-center gap-x-4 py-2 text-sm"

/** Access for a member who may not see the policy: what they themselves can reach, and nothing else. */
export function MyAccess({ workspace }: { workspace: string }) {
  const access = useApiQuery(myAccessQuery(workspace))
  const targets = access.data && reachableTargets(access.data)
  const count = useCount("targets", targets?.length, 3)
  const [list, heightOf] = useKeptRows("targets", Boolean(targets))
  return (
    <>
      <p className="pb-3 text-sm text-muted-foreground">Owners and admins manage access. Ask one of them for more.</p>
      {access.isError ? (
        <p className="text-sm text-destructive">
          <ErrorMessage error={access.error} />
        </p>
      ) : count === 0 ? (
        <p className="border-t border-divider py-3 text-sm">Nothing in this workspace yet.</p>
      ) : (
        <ul ref={list} className="flex flex-col divide-y divide-divider border-y border-divider" data-my-access>
          {!targets &&
            Array.from({ length: count }, (_, row) => (
              <li key={row} style={{ height: heightOf(row) }} className={line}>
                <TextSkeleton line="min-w-0 flex-1 basis-48" className="w-36" />
                <TextSkeleton line="min-w-0 flex-[2] basis-60" className="w-56" />
              </li>
            ))}
          {targets?.map(({ target, actions }) => (
            <li key={target} className={line}>
              <span className="min-w-0 flex-1 basis-48 truncate font-medium">{target}</span>
              <span className="min-w-0 flex-[2] basis-60 text-muted-foreground">
                {actions
                  .map(
                    ({ action, ports }) =>
                      (actionLabels[action] ?? action) + (ports ? ` (ports ${ports.replaceAll(",", ", ")})` : ""),
                  )
                  .join(", ")}
              </span>
            </li>
          ))}
        </ul>
      )}
    </>
  )
}
