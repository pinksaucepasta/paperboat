import type { Metadata } from "next"
import { activityParams, defaultLogFilters, logPageSize } from "@/lib/logs-params"
import { queryKeys } from "@/lib/query-keys"
import { sections } from "@/lib/sections"
import { UrlScope } from "@/components/list-toolbar"
import { SectionPage } from "@/components/section-page"
import { LogsPage } from "@/components/logs/logs-page"
import { WithSession } from "@/components/with-session"

export const metadata: Metadata = { title: sections.logs.title }

// The first page of the unfiltered activity (what the page opens on), read on the server. Its key is the
// filter's query string, which for the default filter is the workspace alone (lib/logs.ts).
const reads = (workspace: string) => {
  const params = activityParams({ workspace, filters: defaultLogFilters }).toString()
  return [{ key: queryKeys.activity(params), path: `activity?${params}&limit=${logPageSize}`, infinite: true }]
}

export default function Page() {
  return (
    <WithSession reads={reads}>
      <SectionPage id="logs">
        {/* The page reads ?machine= and its filters, which stream in after the static shell. */}
        <UrlScope>
          <LogsPage />
        </UrlScope>
      </SectionPage>
    </WithSession>
  )
}
