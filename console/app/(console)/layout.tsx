import { Suspense } from "react"
import { AnalyticsPageviews } from "@/components/analytics-pageviews"
import { PresenceWatch } from "@/components/presence-watch"
import { AnnouncementBanner } from "@/components/announcement-banner"
import { AppSidebar } from "@/components/app-sidebar"
import { ActiveNavigation, Navigation } from "@/components/navigation"
import { statusUrl } from "@/lib/status-url"
import { StatusUrl } from "@/components/help-links"
import { QuotaBanner } from "@/components/quota-banner"
import { SidebarInset, SidebarProvider } from "@/components/ui/sidebar"
import { UserMenu } from "@/components/user-menu"
import { ServerMaintenance, WithSession } from "@/components/with-session"
import { WorkspacePage } from "@/components/workspace-page"

export default function ConsoleLayout({ children }: LayoutProps<"/">) {
  return (
    // null, not undefined: a server component's undefined props never reach the browser, and React then reports a provider without a value.
    <StatusUrl value={statusUrl(process.env.PAPERBOAT_SITE_URL, process.env.PAPERBOAT_STATUS_URL) ?? null}>
    <SidebarProvider>
      <AppSidebar
        navigation={
          // The active item depends on the URL, which streams in after the static shell.
          <Suspense fallback={<Navigation pathname={null} />}>
            <ActiveNavigation />
          </Suspense>
        }
        userMenu={
          <WithSession>
            <UserMenu />
          </WithSession>
        }
      />
      <SidebarInset className="min-w-0">
        <Suspense>
          <ServerMaintenance />
        </Suspense>
        <Suspense>
          <AnalyticsPageviews />
          <PresenceWatch />
        </Suspense>
        <WithSession>
          <QuotaBanner />
          <AnnouncementBanner />
          <WorkspacePage>{children}</WorkspacePage>
        </WithSession>
      </SidebarInset>
    </SidebarProvider>
    </StatusUrl>
  )
}
