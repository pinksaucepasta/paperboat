import { Suspense } from "react"
import { AnalyticsPageviews } from "@/components/analytics-pageviews"
import { PresenceWatch } from "@/components/presence-watch"

/** Terminal pages take the whole tab, without the console's sidebar (see components/terminal/terminal-page.tsx). */
export default function TerminalLayout({ children }: { children: React.ReactNode }) {
  return (
    <>
      <Suspense>
        <AnalyticsPageviews guests />
        <PresenceWatch />
      </Suspense>
      {children}
    </>
  )
}
