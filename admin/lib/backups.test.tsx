import { expect, test } from "bun:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { renderToStaticMarkup } from "react-dom/server"

const { Backups } = await import("@/components/settings/backups")

test("a server without pbh is not told to run it", () => {
  const client = new QueryClient()
  client.setQueryData(["backup-plan"], { state: "none", schedule: "0 1 * * *", any_second: false, keep_days: 14 })
  const html = renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <Backups />
    </QueryClientProvider>,
  )
  expect(html).toContain("Nothing backs up the database")
  expect(html).not.toContain("Run pbh")
})
