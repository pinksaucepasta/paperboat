import type { Metadata } from "next"
import { Suspense } from "react"
import { sections } from "@/lib/sections"
import { Crumb, CrumbLink, PageHeader } from "@/components/page-header"
import { PageMain } from "@/components/page-main"
import { CompanySetup } from "@/components/team/company-setup"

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
        <Suspense>
          <CompanySetup />
        </Suspense>
      </PageMain>
    </>
  )
}
