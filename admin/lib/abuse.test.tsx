import { expect, mock, test } from "bun:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { renderToStaticMarkup } from "react-dom/server"

let search = ""
const nextNavigation = await import("next/navigation")
mock.module("next/navigation", () => ({
  ...nextNavigation,
  useSearchParams: () => new URLSearchParams(search),
}))

const { default: AbusePage } = await import("@/app/(panel)/abuse/page")
const { CustomerAttention } = await import("@/components/customers/attention")
const { SidebarProvider } = await import("@/components/sidebar")
const { operatorQuery } = await import("@/lib/api")
import type { Operator } from "@/lib/api"

const cloudFeatures: Operator["features"] = ["billing", "status_page", "releases", "error_tracker", "analytics"]
const selfhostFeatures: Operator["features"] = ["own_accounts", "mail", "server_storage", "personal_bucket"]

function renderWithOperator(features: Operator["features"], node: React.ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData<Operator>(operatorQuery.key, {
    email: "admin@example.test",
    name: "Admin",
    role: "admin",
    mfa: "verified",
    features,
  })
  // Loaded: the box says what is wrong once it knows all of it.
  client.setQueryData(["stuck-payments", "personal", "usr_1"], { items: [] })
  const html = renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <SidebarProvider>{node}</SidebarProvider>
    </QueryClientProvider>,
  )
  return { html, client }
}

test("the abuse page shows only Blocked addresses on self-hosted and keeps Reports on cloud", () => {
  search = "tab=reports"
  const selfhost = renderWithOperator(selfhostFeatures, <AbusePage />)
  expect(selfhost.html).toContain("Blocked addresses")
  expect(selfhost.html).toContain("Search by address or IP")
  expect(selfhost.html).not.toContain("Abuse")
  expect(selfhost.html).not.toContain("Reports")
  expect(selfhost.html).not.toContain('role="tablist"')
  expect(selfhost.client.getQueryCache().findAll({ queryKey: ["open-reports"] })).toHaveLength(0)

  const cloud = renderWithOperator(cloudFeatures, <AbusePage />)
  expect(cloud.html).toContain("Abuse")
  expect(cloud.html).toContain("Reports")
  expect(cloud.html).toContain("Blocked")
  expect(cloud.html).toContain('role="tablist"')
  expect(cloud.html).not.toContain("Blocked addresses")
  expect(cloud.client.getQueryCache().findAll({ queryKey: ["open-reports"] })).toHaveLength(1)
  search = ""
})

test("customer needs attention hides open abuse reports on self-hosted and shows them on cloud", () => {
  const node = (
    <CustomerAttention
      scope="personal"
      id="usr_1"
      customer={{ billing_state: "free", open_abuse_reports: 2 }}
      banned={false}
      entitlements={null}
      unban={() => {}}
      give={() => {}}
    />
  )
  const selfhost = renderWithOperator(selfhostFeatures, node)
  expect(selfhost.html).not.toContain("open abuse report")
  expect(selfhost.html).not.toContain("Open reports")
  expect(selfhost.html).not.toContain("/abuse")

  const cloud = renderWithOperator(cloudFeatures, node)
  expect(cloud.html).toContain("2 open abuse reports")
  expect(cloud.html).toContain("Open reports")
  expect(cloud.html).toContain('href="/abuse"')
})
