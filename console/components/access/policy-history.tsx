"use client"

import { useInfiniteQuery, useQuery } from "@tanstack/react-query"
import { useState } from "react"
import { meQuery, useApiQuery } from "@/lib/api"
import {
  madeBy,
  personName,
  policyVersionQuery,
  policyVersionsQuery,
  restorePolicy,
  type Policy,
  type PolicyVersion,
} from "@/lib/policy"
import { ChangesDialog } from "@/components/access/changes-dialog"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { TextSkeleton } from "@/components/skeletons"
import { useKeptHeight } from "@/components/kept"
import { useCount } from "@/lib/last-count"
import { Skeleton } from "@/components/ui/skeleton"
import { ToggleGroup, ToggleGroupItem } from "@/components/toggle-group"
import { ErrorMessage } from "@/components/error-reference"
import { LoadError } from "@/components/load-error"
import { useIsMobile } from "@/hooks/use-mobile"
import { orReload } from "@/lib/load-later"

const kinds: Record<PolicyVersion["kind"], string> = {
  saved: "Saved",
  restored: "Restored",
  rewritten: "Rewritten",
  migrated: "From earlier grants",
}

/** Every saved version, newest first; compare one with the current file and restore it. */
export function PolicyHistory({
  workspace,
  policy,
  keepDraft,
}: {
  workspace: string
  policy: Policy
  /** Puts the unsaved file away for a reload. */
  keepDraft: () => void
}) {
  const me = useApiQuery(meQuery).data
  const versions = useInfiniteQuery(policyVersionsQuery(workspace))
  const items = versions.data?.pages.flatMap((page) => page.items) ?? []
  const total = versions.data?.pages[0]?.total ?? 0
  const [open, setOpen] = useState<number | null>(null)
  const [restoring, setRestoring] = useState<number | null>(null)
  useCount("versions", versions.data && Math.min(items.length, 20))
  if (versions.isPending) return <LoadingVersions />
  if (versions.isError)
    return (
      <p className="text-sm text-destructive">
        <ErrorMessage error={versions.error} />
      </p>
    )
  if (!items.length) return <p className="text-sm text-muted-foreground">No versions yet.</p>
  const about = (version: PolicyVersion) => (
    <>
      <Time iso={version.created_at} relative />
      {policy.workspace !== "personal" &&
        ` · ${version.author ? madeBy(version.author, personName(policy.names, version.author), me?.email) : "Paperboat"}`}
      {version.api_token && ` with API token ${version.api_token}`}
      {version.recipe && ` with recipe ${version.recipe}`}
      {(version.gained > 0 || version.lost > 0) && ` · ${version.gained} gained, ${version.lost} lost`}
    </>
  )
  return (
    <div className="flex flex-col border-t border-divider">
      {items.map((version) => (
        <div key={version.version} className="flex flex-col border-b border-divider" data-version={version.version}>
          <div className={versionRow}>
            <span className="w-10 shrink-0 font-medium tabular-nums">v{version.version}</span>
            {/* Where the columns don't fit, the line opens who saved it and when. */}
            <button
              type="button"
              aria-expanded={open === version.version}
              className="min-w-0 flex-1 truncate rounded-sm text-left outline-none focus-visible:ring-2 focus-visible:ring-ring/30 md:pointer-events-none"
              onClick={() => setOpen(open === version.version ? null : version.version)}
            >
              {version.message || kinds[version.kind]}
            </button>
            <span className="hidden min-w-0 flex-[2] truncate text-muted-foreground md:block">{about(version)}</span>
            <span className="flex w-40 shrink-0 justify-end gap-3">
              {version.version === policy.version ? (
                <span className="text-muted-foreground">Current</span>
              ) : (
                <>
                  <Button variant="outline" onClick={() => setOpen(open === version.version ? null : version.version)}>
                    {open === version.version ? "Hide diff" : "Diff"}
                  </Button>
                  {policy.can_edit === "all" && (
                    <Button variant="outline" onClick={() => setRestoring(version.version)}>
                      Restore
                    </Button>
                  )}
                </>
              )}
            </span>
          </div>
          {open === version.version && (
            <>
              <p className="pb-3 text-sm text-muted-foreground md:hidden">{about(version)}</p>
              <VersionDiff workspace={workspace} version={version.version} current={policy} keepDraft={keepDraft} />
            </>
          )}
        </div>
      ))}
      <div className="flex items-center gap-3 pt-3 text-sm text-muted-foreground">
        <span>
          {items.length} of {total} versions
        </span>
        {versions.hasNextPage && (
          <Button variant="secondary" onClick={() => versions.fetchNextPage()} disabled={versions.isFetchingNextPage}>
            {versions.isFetchingNextPage ? "Loading…" : "Load more"}
          </Button>
        )}
        {versions.isFetchNextPageError && <span className="text-destructive">Couldn’t load more. Try again.</span>}
      </div>
      {restoring !== null && (
        <ChangesDialog
          names={policy.names}
          workspace={workspace}
          title={`Restore version ${restoring}`}
          verb="Restore"
          run={(fields) =>
            restorePolicy(workspace, { version: restoring, expected_version: policy.version, ...fields })
          }
          onClose={() => setRestoring(null)}
          onDone={() => setRestoring(null)}
        />
      )}
    </div>
  )
}

const versionRow = "flex min-h-12 items-center gap-3 py-2 text-sm"

/** As many versions as last time. */
export function LoadingVersions() {
  const rows = useCount("versions", undefined, 5)
  return (
    <div className="flex flex-col border-t border-divider">
      {Array.from({ length: rows }, (_, row) => (
        <div key={row} className="border-b border-divider">
          <div className={versionRow}>
            <TextSkeleton line="w-10 shrink-0" className="w-6" />
            <TextSkeleton line="min-w-0 flex-1" className="w-40" />
            <TextSkeleton line="hidden min-w-0 flex-[2] md:flex" className="w-56" />
            <TextSkeleton line="w-40 shrink-0 justify-end" className="w-32" />
          </div>
        </div>
      ))}
      <TextSkeleton line="pt-3 text-sm box-content" className="w-32" />
    </div>
  )
}

function VersionDiff({
  workspace,
  version,
  current,
  keepDraft,
}: {
  workspace: string
  version: number
  current: Policy
  keepDraft: () => void
}) {
  const old = useApiQuery(policyVersionQuery(workspace, version))
  const before = old.data?.policy
  const phone = useIsMobile()
  const [style, setStyle] = useState("unified")
  // The diff library and the JSONC grammar arrive with the first diff opened, not with the page.
  const view = useQuery({
    queryKey: ["policy-diff", workspace, version, current.version],
    // Its worker and grammar are files of the release too, so they are inside.
    queryFn: ({ signal }) =>
      orReload(async () => {
        const code = await import("@/components/code-view")
        return { CodeDiff: code.CodeDiff, diff: await code.loadDiff(before!, current.policy, "jsonc", signal) }
      }, keepDraft)(),
    enabled: before !== undefined && before !== current.policy,
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
  })
  // As high as the last one that was opened.
  const [box, height = 96] = useKeptHeight("diff", Boolean(view.data))
  const failed = old.isError ? old : view.isError ? view : null
  if (failed)
    return <LoadError what="the diff" error={failed.error} retry={() => void failed.refetch()} className="py-3" />
  if (before === current.policy) return <p className="pb-3 text-sm text-muted-foreground">Same as the current file.</p>
  return (
    <div className="mb-3 overflow-hidden surface rounded-lg" data-policy-diff={view.data && ""}>
      <div className="flex min-h-9 flex-wrap items-center justify-between gap-2 px-3 py-1 text-xs text-muted-foreground">
        <span>
          v{version} compared with v{current.version} (current)
        </span>
        {!phone && (
          <ToggleGroup
            value={[style]}
            onValueChange={(next) => next[0] && setStyle(next[0])}
            variant="outline"
            spacing={0}
            aria-label="Diff layout"
          >
            <ToggleGroupItem value="unified">Unified</ToggleGroupItem>
            <ToggleGroupItem value="split">Split</ToggleGroupItem>
          </ToggleGroup>
        )}
      </div>
      {view.data ? (
        <div ref={box}>
          <view.data.CodeDiff diff={view.data.diff} split={!phone && style === "split"} />
        </div>
      ) : (
        <Skeleton className="rounded-none" style={{ height }} />
      )}
    </div>
  )
}
