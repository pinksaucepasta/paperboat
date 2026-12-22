import type { Metadata } from "next"
import { sections } from "@/lib/sections"
import { AccessPage } from "@/components/access/access-page"
import { UrlScope } from "@/components/list-toolbar"
import { SectionPage } from "@/components/section-page"

export const metadata: Metadata = { title: sections.access.title }

export default function Page() {
  return (
    <SectionPage id="access">
      <UrlScope>
        <AccessPage />
      </UrlScope>
    </SectionPage>
  )
}
