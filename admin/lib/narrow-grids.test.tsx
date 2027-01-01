import { expect, test } from "bun:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { renderToStaticMarkup } from "react-dom/server"

const { Overview } = await import("@/components/overview/overview")
const { Facts } = await import("@/components/page")
const { SidebarProvider } = await import("@/components/sidebar")
const { operatorQuery } = await import("@/lib/api")
import type { Operator } from "@/lib/api"

// A grid without columns sizes its one column to the longest unbroken line, which scrolls a phone sideways.
test("lists that are one column on a phone keep to its width", () => {
  const client = new QueryClient()
  client.setQueryData<Operator>(operatorQuery.key, {
    email: "admin@example.test",
    name: "Admin",
    role: "admin",
    mfa: "verified",
    features: [],
  })
  const html = renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <SidebarProvider>
        <Overview />
        <Facts rows={[["Name", "value"]]} />
      </SidebarProvider>
    </QueryClientProvider>,
  )
  const grids = [...html.matchAll(/class="([^"]*)"/g)]
    .map((m) => m[1].split(" "))
    .filter((names) => names.includes("grid"))
  expect(grids.length).toBeGreaterThanOrEqual(4)
  for (const names of grids) expect(names.some((n) => n.startsWith("grid-cols-"))).toBe(true)
})
