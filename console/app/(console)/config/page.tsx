import type { Metadata } from "next"
import { queryKeys } from "@/lib/query-keys"
import { sections } from "@/lib/sections"
import { UrlScope } from "@/components/list-toolbar"
import { SectionPage } from "@/components/section-page"
import { ConfigSync } from "@/components/config/config-sync"
import { WithSession } from "@/components/with-session"

export const metadata: Metadata = { title: sections.config.title }

type StatusPage = { environments: unknown[] | null; pagination: { total: number } }

// The first page of machines in one sync state, shaped as lib/config-sync.ts's configStatusQuery and cursorPage return it.
const status = (options: { workspace: string; q?: string; state: string; page?: number }) => ({
  key: queryKeys.configStatus(options),
  path: `config-sync/status?${new URLSearchParams({ workspace: options.workspace, limit: "50", state: options.state })}`,
  select: (data: Record<string, unknown>) => {
    const page = data as unknown as StatusPage
    return { items: page.environments ?? [], total: page.pagination.total, page: 1 }
  },
})

// Everything that decides the page's height is read on the server, with the options the page asks with: the
// conflict notice above the list would otherwise push it down once it is known.
const reads = (workspace: string) => [
  { key: queryKeys.githubStatus, path: "github/status" },
  status({ workspace, q: "", state: "configured", page: 1 }),
  status({ workspace, q: "", state: "disabled", page: 1 }),
  status({ workspace, state: "conflict" }),
  { key: queryKeys.configRepositories(1, "personal"), path: "config-repositories?workspace=personal&limit=20&offset=0" },
  ...(workspace === "personal"
    ? []
    : [
        {
          key: queryKeys.teamConfigDefault(workspace),
          path: `teams/${encodeURIComponent(workspace)}/config-default?workspace=${encodeURIComponent(workspace)}`,
        },
      ]),
]

export default function Page() {
  return (
    <WithSession reads={reads}>
      <SectionPage id="config">
        {/* The view reads ?machine=, which streams in after the static shell. */}
        <UrlScope>
          <ConfigSync />
        </UrlScope>
      </SectionPage>
    </WithSession>
  )
}
