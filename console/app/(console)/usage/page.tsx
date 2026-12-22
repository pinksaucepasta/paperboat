import type { Metadata } from "next"
import { Suspense } from "react"
import { sections } from "@/lib/sections"
import { UrlScope } from "@/components/list-toolbar"
import { SectionPage } from "@/components/section-page"
import { UsagePage } from "@/components/usage/usage-page"
import { WorkspaceFromLink } from "@/components/usage/workspace-from-link"
import { WithSession } from "@/components/with-session"

export const metadata: Metadata = { title: sections.usage.title }

export default function Page() {
  return (
    // The allowance arrives with the session. Usage itself takes a second or more and would hold the page back.
    <WithSession>
      <SectionPage id="usage">
        {/* ?workspace= (useSearchParams), which a prerender can't know; it draws nothing. */}
        <Suspense>
          <WorkspaceFromLink />
        </Suspense>
        {/* The page reads ?machine=, which streams in after the static shell. */}
        <UrlScope>
          <UsagePage />
        </UrlScope>
      </SectionPage>
    </WithSession>
  )
}
