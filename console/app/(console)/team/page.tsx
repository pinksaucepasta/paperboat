import type { Metadata } from "next"
import { Suspense } from "react"
import { queryKeys } from "@/lib/query-keys"
import { sections } from "@/lib/sections"
import { SectionPage } from "@/components/section-page"
import { TeamPage, TeamsSkeleton } from "@/components/team/team-page"
import { WithSession } from "@/components/with-session"

export const metadata: Metadata = { title: sections.team.title }

// The team (lib/teams.ts teamQuery) or, in Personal, the invitations waiting for you: the page arrives filled in.
const reads = (workspace: string) => {
  if (workspace === "personal") return [{ key: queryKeys.myInvitations, path: "team-invitations", field: "items" }]
  const path = `teams/${encodeURIComponent(workspace)}`
  const list = (name: string) => `${path}/${name}?limit=200`
  return [
    {
      key: queryKeys.team(workspace),
      path,
      lists: { members: list("members"), grants: list("grants"), machines: list("machines") },
    },
    { key: [...queryKeys.team(workspace), "machine-access"], path: list("machine-access"), field: "items" },
    { key: queryKeys.teamInvitations(workspace), path: `${path}/invitations`, field: "items" },
  ]
}

export default function Page() {
  return (
    <WithSession reads={reads}>
      <SectionPage id="team">
        {/* TeamPage reads ?team= and ?tab= (useSearchParams), which a prerender can't know. */}
        <Suspense fallback={<TeamsSkeleton />}>
          <TeamPage />
        </Suspense>
      </SectionPage>
    </WithSession>
  )
}
