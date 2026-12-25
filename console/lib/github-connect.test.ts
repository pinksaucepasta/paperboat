import { afterEach, describe, expect, mock, spyOn, test } from "bun:test"
import { focusManager, QueryClient, QueryObserver } from "@tanstack/react-query"

mock.module("server-only", () => ({}))
process.env.PAPERBOAT_SERVER_URL = "http://control.example.test"
process.env.WORKOS_REDIRECT_URI = "http://console.example.test/auth/callback"
const { finishConnect, githubCallbackQuery } = await import("@/lib/github")
const { POST } = await import("@/app/api/v1/[...path]/route")

const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})

const tab = new Map<string, string>()
globalThis.sessionStorage = {
  getItem: (key: string) => tab.get(key) ?? null,
  setItem: (key: string, value: string) => void tab.set(key, value),
} as unknown as Storage

/**
 * This tab left for GitHub knowing the accounts marked `known`. The callback answers `refusal` (the one-time code is spent); `accounts` are
 * connected now.
 */
function server(
  accounts: { login: string; known?: boolean; broken?: boolean }[],
  refusal = { status: 401, code: "github_oauth_failed" },
) {
  const validated = accounts.flatMap(({ known }, i) => (known ? [[String(i + 1), "2026-01-01T00:00:00Z"]] : []))
  tab.set("pb-github-connect", JSON.stringify({ validated: Object.fromEntries(validated) }))
  const posts: string[] = []
  globalThis.fetch = (async (input: string | URL, init?: RequestInit) => {
    if (String(input).endsWith("/github/status"))
      return Response.json({
        data: {
          accounts: accounts.map(({ login, broken = false }, i) => ({
            id: String(i + 1),
            login,
            scopes: [],
            missing_scopes: [],
            last_validated_at: "2026-01-01T00:00:00Z",
            install_required: false,
            reconnect_required: broken,
          })),
          config_repo_provisioned: false,
        },
      })
    posts.push(`${init?.method} ${input}`)
    return Response.json({ error: { code: refusal.code, message: "refused" } }, { status: refusal.status })
  }) as typeof fetch
  return posts
}

describe("finishing a GitHub connect", () => {
  test.each([
    { status: 401, code: "github_oauth_failed" },
    { status: 403, code: "oauth_state_failed" },
    { status: 503, code: "unavailable" },
  ])("a repeated callback ($code) for a completed connect is a success", async (refusal) => {
    server([{ login: "earlier", known: true }, { login: "new" }], refusal)
    expect(await finishConnect("spent", "state")).toMatchObject({ connected_account_id: "2" })
  })

  test("a failed connect that left nothing connected stays an error", async () => {
    server([])
    expect(finishConnect("spent", "state")).rejects.toMatchObject({ code: "github_oauth_failed" })
  })

  test("a further account that failed is not covered up by the one connected before", async () => {
    server([{ login: "earlier", known: true }], { status: 503, code: "provider_unavailable" })
    expect(finishConnect("code", "state")).rejects.toMatchObject({ code: "provider_unavailable" })
  })

  test("a failed reconnect of a refused connection stays an error", async () => {
    server([{ login: "refused", broken: true }])
    expect(finishConnect("code", "state")).rejects.toMatchObject({ code: "github_oauth_failed" })
  })

  test("a refusal of this GitHub account is shown even with another connection", async () => {
    server([{ login: "new" }], { status: 409, code: "github_identity_conflict" })
    expect(finishConnect("code", "state")).rejects.toMatchObject({ code: "github_identity_conflict" })
  })

  // `pb` waits for the answer, so a decline is sent; an earlier connection does not turn it into a success.
  test("a declined connect is reported and stays an error", async () => {
    const posts = server([{ login: "earlier", known: true }], { status: 410, code: "github_link_expired" })
    expect(finishConnect("", "state")).rejects.toMatchObject({ code: "github_link_expired" })
    await Bun.sleep(0)
    expect(posts.length).toBe(1)
  })

  test("the one-time code is never sent again by itself", async () => {
    const posts = server([])
    const client = new QueryClient()
    client.mount()
    const watch = () => new QueryObserver(client, githubCallbackQuery("spent", "state")).subscribe(() => {})
    const stop = watch()
    await Bun.sleep(50)
    focusManager.setFocused(false)
    focusManager.setFocused(true)
    const again = watch()
    await Bun.sleep(50)
    stop()
    again()
    client.unmount()
    focusManager.setFocused(undefined)
    expect(posts.length).toBe(1)
  })

  test("the console waits for the connect longer than for an ordinary request", async () => {
    const deadlines: number[] = []
    const timeout = AbortSignal.timeout.bind(AbortSignal)
    const spy = spyOn(AbortSignal, "timeout").mockImplementation((ms) => (deadlines.push(ms), timeout(ms)))
    globalThis.fetch = (async () => Response.json({ data: {} })) as unknown as typeof fetch
    const call = (path: string) =>
      POST(
        new Request(`http://console.example.test/api/v1/${path}`, {
          method: "POST",
          headers: { origin: "http://console.example.test", cookie: "pb-dev-session=s; pb-dev-csrf=c" },
          body: "{}",
        }),
        { params: Promise.resolve({ path: path.split("/") }) },
      )
    await call("github/oauth/callback")
    expect(deadlines).toEqual([65_000])
    deadlines.length = 0
    await call("github/oauth/start")
    expect(deadlines).toEqual([10_000])
    for (const path of [
      "environment/scopes/personal/a/records",
      "environment/rotate-personal",
      "environment/rotate-personal/op/scopes",
      "environment/teams/t/rotate",
    ]) {
      deadlines.length = 0
      await call(path)
      expect(deadlines).toEqual([100_000])
    }
    spy.mockRestore()
  })
})
