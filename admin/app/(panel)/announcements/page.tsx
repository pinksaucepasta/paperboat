"use client"

import { AnnouncementList } from "@/components/announcements"
import { NoticeList } from "@/components/notices"
import { Page } from "@/components/page"
import { Tabbed } from "@/components/page-tabs"
import { useTab } from "@/lib/url-state"

export default function AnnouncementsPage() {
  const [view, setView] = useTab(["console", "email"])
  return (
    <Page title="Announcements">
      <Tabbed label="Announcements" value={view} onChange={setView} tabs={[["console", "In the console"], ["email", "Customer notices"]]}>
        {view === "console" ? <AnnouncementList /> : <NoticeList />}
      </Tabbed>
    </Page>
  )
}
