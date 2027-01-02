import { expect, mock, test } from "bun:test"
import { renderToReadableStream } from "react-dom/server"

const nextServer = await import("next/server") // mock.module is process-wide: keep every export the other test files use
mock.module("next/server", () => ({ ...nextServer, connection: async () => {} })) // outside a request scope it throws
const { default: FindTeamSignInPage } = await import("@/app/login/team/page")

test("a self-hosted server has no page that finds a team's company sign-in", async () => {
  const errors: string[] = []
  const { window } = globalThis
  process.env.PAPERBOAT_SELF_HOSTED = "true"
  // @ts-expect-error -- the page runs on the server, where the setting comes from the environment
  delete globalThis.window
  try {
    const stream = await renderToReadableStream(<FindTeamSignInPage />, {
      onError: (error) => void errors.push(String((error as { digest?: string }).digest)),
    })
    await stream.allReady
  } finally {
    delete process.env.PAPERBOAT_SELF_HOSTED
    if (window) globalThis.window = window
  }
  expect(errors).toEqual(["NEXT_HTTP_ERROR_FALLBACK;404"])
})
