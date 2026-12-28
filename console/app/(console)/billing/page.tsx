import type { Metadata } from "next"
import { Suspense } from "react"
import { sections } from "@/lib/sections"
import { NeedsFeature } from "@/components/needs-feature"
import { SectionPage } from "@/components/section-page"
import { WithSession } from "@/components/with-session"
import { queryKeys } from "@/lib/query-keys"
import { billingPath } from "@/lib/server/prefetch"
import { BillingPage } from "@/components/billing/billing-page"
import { WorkspaceFromLink } from "@/components/usage/workspace-from-link"

export const metadata: Metadata = { title: sections.billing.title }

const reads = (workspace: string) => [
  { key: queryKeys.billingProducts(workspace), path: `${billingPath(workspace)}/products`, field: "items" },
]

export default function Page() {
  return (
    <WithSession reads={reads}>
      <NeedsFeature name="billing">
        <Suspense>
          <WorkspaceFromLink />
        </Suspense>
        <SectionPage id="billing">
          <BillingPage />
        </SectionPage>
      </NeedsFeature>
    </WithSession>
  )
}
