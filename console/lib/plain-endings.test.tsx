import { expect, test } from "bun:test"
import { hashKey, QueryClient, QueryClientProvider } from "@tanstack/react-query"
import type { ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { clientConfigQuery, meQuery, ServerQueries } from "@/lib/api"
import { ConfirmationMail } from "@/components/confirmation-mail"
import { WhoseComputer } from "@/components/cli/cli-authorize"

const email = "ada@example.test"
const served = new Set([clientConfigQuery, meQuery].map((query) => hashKey(query.queryKey)))
const html = (page: ReactNode, features?: string[], hide = true) => {
  const client = new QueryClient()
  if (features) client.setQueryData(clientConfigQuery.queryKey, { features } as never)
  client.setQueryData(meQuery.queryKey, { hide_email: hide } as never)
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <ServerQueries value={served}>{page}</ServerQueries>
    </QueryClientProvider>,
  )
}

test("a deleted account is told of a mail only where the server sends mail", () => {
  expect(html(<ConfirmationMail />, ["mail"])).toContain("confirmation")
  expect(html(<ConfirmationMail />, ["billing"])).toBe("")
  expect(html(<ConfirmationMail />)).toBe("")
})

test("the page after an approval says what the computer belongs to, and keeps a hidden address hidden", () => {
  const own = html(<WhoseComputer computer="laptop" enroll email={email} />)
  expect(own).toContain("laptop now belongs to your personal account")
  expect(own).not.toContain(email)
  expect(html(<WhoseComputer computer="laptop" enroll team="Acme" email={email} />)).toContain(
    "belongs to the team Acme.",
  )
  const again = html(<WhoseComputer computer="laptop" enroll={false} email={email} />, [], false)
  expect(again).toContain("laptop is signed in as")
  expect(again).toContain(email)
})
