import type { Metadata } from "next"
import { sections } from "@/lib/sections"
import { SectionPage } from "@/components/section-page"
import { EnvironmentPage } from "@/components/environment/environment-page"

export const metadata: Metadata = { title: sections.environment.title }

export default function Page() {
  return (
    <SectionPage id="environment" machineScoped={false}>
      <EnvironmentPage tab="settings" />
    </SectionPage>
  )
}
