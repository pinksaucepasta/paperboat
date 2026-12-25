import { afterEach, expect, test } from "bun:test"
import { lockVault } from "@/lib/envvault/crypto"
import {
  createShare,
  openShareLink,
  sharedReplay,
  validSecret,
  type RecordingShare,
  type SharedAbout,
  type ShareState,
} from "@/lib/recording-share"
import { renameRecording } from "@/lib/recordings"
import { buildSentryOptions } from "@/lib/sentry-options"
import nextConfig from "../next.config"

// A share's link opens one recording; its secret stays in the browser, whoever asks.

const secret = "s".repeat(43)
const real = {
  Worker: globalThis.Worker,
  fetch: globalThis.fetch,
  window: globalThis.window,
  addEventListener: globalThis.addEventListener,
}
afterEach(() => {
  lockVault()
  Object.assign(globalThis, real)
})

/** A vault worker that answers by action, and a server that answers by "METHOD path"; both keep what they were asked. */
function fakes(vault: Record<string, object>, server: Record<string, () => Response>) {
  const asked: Record<string, unknown>[] = []
  const sent: { route: string; body: Record<string, unknown> | undefined }[] = []
  class FakeWorker {
    onmessage?: (event: { data: { id: number; reply: string } }) => void
    onerror?: () => void
    postMessage({ id, request }: { id: number; request: string }) {
      const body = JSON.parse(request) as { action: string }
      asked.push(body)
      queueMicrotask(() => this.onmessage?.({ data: { id, reply: JSON.stringify({ data: vault[body.action] }) } }))
    }
    terminate() {}
  }
  Object.assign(globalThis, {
    Worker: FakeWorker,
    addEventListener: globalThis.addEventListener ?? (() => {}),
    window: {
      ...globalThis.window,
      addEventListener: () => {},
      location: { origin: "https://dashboard.example.test", pathname: "/", search: "" },
    },
    fetch: async (url: string, init?: RequestInit) => {
      const route = `${init?.method ?? "GET"} ${url.replace("/api/v1/", "")}`
      sent.push({ route, body: init?.body ? JSON.parse(String(init.body)) : undefined })
      return server[route]?.() ?? new Response(null, { status: 500 })
    },
  })
  return { asked, sent }
}

const share: RecordingShare = {
  id: "rsh_1",
  audience: "public",
  allowed_emails: [],
  expires_at: null,
  created_by: "acc_1",
  created_at: "2026-12-23T10:00:00Z",
  secret_sealed: "se+/",
}
const state: ShareState = {
  share: null,
  public_refused: "",
  emails_refused: "",
  team_id: "team_1",
  key_generation: 3,
  key_sealed: "ke+/",
  name_sealed: "nm+/",
  command_sealed: null,
  viewer_key: { generation: 4, sealed: "vk+/" },
  chain: [],
}

test("sharing sends the server sealed bytes and never the link's secret", async () => {
  const { asked, sent } = fakes(
    {
      "recording-share-create": { secret, secret_sealed: "se-_", key_sealed: "k2-_", name_sealed: "n2-_" },
      "recording-share-secret": { secret },
    },
    { "POST recordings/rec_1/share": () => Response.json({ data: share }) },
  )
  const made = await createShare("rec_1", state, "specific_emails", ["ana@example.test"], 604_800)
  expect(made.secret).toBe(secret)
  expect(asked[0]).toMatchObject({
    recording_id: "rec_1",
    key_generation: 3,
    key_sealed: "ke-_",
    name_sealed: "nm-_",
    viewer_key: { generation: 4, sealed: "vk-_" },
  })
  expect(sent[0].body).toEqual({
    audience: "specific_emails",
    allowed_emails: ["ana@example.test"],
    ttl_seconds: 604_800,
    secret_sealed: "se+/",
    key_sealed: "k2+/",
    name_sealed: "n2+/",
  })
  expect(await openShareLink("rec_1", state, share)).toBe(`https://dashboard.example.test/r/rsh_1#${secret}`)
  expect(JSON.stringify(sent)).not.toContain(secret)
})

test("a visitor's page opens the key and the name with the link's secret, which no request carries", async () => {
  const answer = {
    recording_id: "rec_1",
    key_generation: 3,
    key_sealed: "k2+/",
    name_sealed: "n2+/",
    kind: "terminal",
    started_at: "2026-12-23T10:00:00Z",
    ended_at: "2026-12-23T10:05:00Z",
    archived: false,
  }
  const { asked, sent } = fakes(
    { "recording-share-open": { handle: "h1", name: "deploy box" } },
    { "POST recording-shares/rsh_1/open": () => Response.json({ data: answer }) },
  )
  const seen: SharedAbout[] = []
  const source = sharedReplay("rsh_1", secret, (about) => seen.push(about))
  expect(await source.open(await source.request({ browser_public_key_sha256: "pk" }))).toBe("h1")
  expect(asked).toEqual([
    {
      action: "recording-share-open",
      secret,
      recording_id: "rec_1",
      key_generation: 3,
      key_sealed: "k2-_",
      name_sealed: "n2-_",
    },
  ])
  expect(seen).toEqual([
    { kind: "terminal", started_at: answer.started_at, ended_at: answer.ended_at, name: "deploy box" },
  ])
  expect(JSON.stringify(sent)).not.toContain(secret)
})

test("a share that asks for sign-in is the page's to explain: nobody is sent away from it", async () => {
  const { sent } = fakes(
    {},
    {
      "POST recording-shares/rsh_1/open": () =>
        Response.json({ error: { code: "recording_share_sign_in", message: "Sign in." } }, { status: 401 }),
    },
  )
  const refused = await sharedReplay("rsh_1", secret, () => {})
    .request({ source: "bucket" })
    .catch((error: unknown) => error)
  expect(refused).toMatchObject({ status: 401, code: "recording_share_sign_in" })
  expect(sent).toHaveLength(1)
})

test("renaming a shared recording renames its page too", async () => {
  const { asked, sent } = fakes(
    { "recording-name-seal": { name_sealed: "ne-_", share_name_sealed: "sn-_" } },
    {
      "GET recordings/rec_1/share": () => Response.json({ data: { ...state, share } }),
      "PUT recordings/rec_1/name": () => Response.json({ data: { name_sealed: "ne+/" } }),
    },
  )
  await renameRecording({ id: "rec_1", key_generation: 3 }, state, "prod box")
  expect(asked[0]).toMatchObject({ secret_sealed: "se-_", name: "prod box" })
  expect(sent[1].body).toEqual({ name_sealed: "ne+/", share_name_sealed: "sn+/" })
})

test("only a whole secret is one", () => {
  expect(validSecret(secret)).toBe(true)
  for (const cut of ["", secret.slice(1), `${secret}a`, `${secret.slice(1)}%`]) expect(validSecret(cut)).toBe(false)
})

test("a shared recording's page opens without a session and tells nobody its address", async () => {
  // Read, not imported: other tests of the run replace next/server for good.
  const [, matcher] = /matcher: \[\s*"(.+)",?\s*\]/.exec(
    await Bun.file(new URL("../proxy.ts", import.meta.url)).text(),
  )!
  const gated = new RegExp(`^${matcher}$`)
  expect(gated.test("/r/rsh_1")).toBe(false)
  expect(gated.test("/recordings/rec_1")).toBe(true)
  const rule = (await nextConfig.headers!()).findLast((each) => each.source === "/r/:path*")!
  expect(rule.headers).toEqual([{ key: "Referrer-Policy", value: "no-referrer" }])
})

test("an error report from a shared recording's page carries no part of the link's secret", () => {
  const url = `https://dashboard.example.test/r/rsh_1#${secret}`
  const options = buildSentryOptions("https://key@errors.example.test/1", "release", 1)
  const cause = Object.assign(new Error(`failed at ${url}`), { code: "connection_lost" })
  const event = options.beforeSend!(
    {
      type: undefined,
      transaction: url,
      request: { url, headers: { Referer: url } },
      breadcrumbs: [{ message: url }],
      extra: { url },
      exception: {
        values: [{ type: "Error", value: cause.message, stacktrace: { frames: [{ filename: url, function: "f" }] } }],
      },
    },
    { originalException: cause },
  )
  const trace = options.beforeSendTransaction!(
    {
      type: "transaction",
      transaction: url,
      transaction_info: { source: "url" },
      request: { url },
      spans: [],
    } as never,
    {},
  )
  for (const sent of [event, trace]) {
    expect(sent).toBeTruthy()
    expect(JSON.stringify(sent)).not.toContain(secret.slice(0, 8))
  }
})
