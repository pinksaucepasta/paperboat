import type { Metadata } from "next"
import { sections } from "@/lib/sections"
import { Crumb, CrumbLink, PageHeader } from "@/components/page-header"
import { PageMain } from "@/components/page-main"
import { CompanySetup, LoadingSetup } from "@/components/team/company-setup"
import { Part } from "@/components/part"

export const metadata: Metadata = { title: "Company sign-in" }

/** Setting up a team's company sign-in, step by step (`?team=`, `?step=`). */
export default function Page() {
  return (
    <>
      <PageHeader>
        <CrumbLink href={sections.team.href}>{sections.team.title}</CrumbLink>
        <Crumb>Company sign-in</Crumb>
      </PageHeader>
      <PageMain>
        <Part fallback={<LoadingSetup />}>
          <CompanySetup />
        </Part>
      </PageMain>
    </>
  )
}
