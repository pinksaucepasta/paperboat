import { afterEach, describe, expect, test } from "bun:test"
import { QueryClient, QueryObserver } from "@tanstack/react-query"
import { renderToStaticMarkup } from "react-dom/server"
import { ApiError, usageQuery, usageSinceQuery, usageTimeoutMs, withFields } from "@/lib/api"
import { loadState } from "@/lib/load-state"
import { LoadError } from "@/components/load-error"
import { AllowanceLegend } from "@/components/usage/allowance"

const realFetch = globalThis.fetch
const realTimeout = AbortSignal.timeout.bind(AbortSignal)
afterEach(() => {
  globalThis.fetch = realFetch
  AbortSignal.timeout = realTimeout
})

/** The app's query defaults (packages/ui/components/app-providers.tsx): two more tries for anything but a client error. */
const client = () =>
  new QueryClient({
    defaultOptions: {
      queries: {
        retryDelay: 1,
        retry: (count, error) => count < 2 && !(error instanceof ApiError && error.status >= 400 && error.status < 500),
      },
    },
  })

const unavailable = () =>
  new Response(JSON.stringify({ error: { code: "unavailable", message: "Try again." } }), { status: 503 })

const reads = [
  ["the billing period", () => usageSinceQuery("personal", "2026-12-01T00:00:00.000Z")],
  ["a fixed period", () => usageQuery("personal", "7d")],
] as const

describe("a usage card", () => {
  for (const [name, options] of reads) {
    test(`over ${name} fails after one attempt and never goes back to placeholders`, async () => {
      let calls = 0
      let answer: () => Promise<Response> = async () => unavailable()
      globalThis.fetch = (async () => {
        calls++
        return answer()
      }) as unknown as typeof fetch
      const observer = new QueryObserver(client(), options())
      expect(loadState(observer.getCurrentResult())).toBe("loading")
      const stop = observer.subscribe(() => {})
      await observer.refetch({ cancelRefetch: false })
      expect(calls).toBe(1)
      expect(loadState(observer.getCurrentResult())).toBe("failed")

      // Retry (or a refetch on focus) is in flight: react-query calls this "pending" again.
      let finish = (_: Response) => {}
      answer = () => new Promise<Response>((resolve) => (finish = resolve))
      const again = observer.refetch()
      expect(observer.getCurrentResult().isPending).toBe(true)
      expect(loadState(observer.getCurrentResult())).toBe("failed")
      finish(unavailable())
      await again
      expect(loadState(observer.getCurrentResult())).toBe("failed")
      stop()
    })
  }

  test("keeps its last data through a refetch that fails", async () => {
    const queries = client()
    const options = usageSinceQuery("personal", "2026-12-01T00:00:00.000Z")
    const last = { totals: { upload_bytes: 1, download_bytes: 2, by_path: [] } }
    queries.setQueryData(options.queryKey, last as never)
    let finish = (_: Response) => {}
    globalThis.fetch = (() => new Promise<Response>((resolve) => (finish = resolve))) as unknown as typeof fetch
    const observer = new QueryObserver(queries, options)
    const stop = observer.subscribe(() => {})
    const again = observer.refetch({ cancelRefetch: false })
    expect(loadState(observer.getCurrentResult())).toBe("ready")
    finish(unavailable())
    await again
    const result = observer.getCurrentResult()
    expect(result.isError).toBe(true)
    expect(loadState(result)).toBe("ready")
    expect(result.data).toEqual(last as never)
    stop()
  })

  test("replaces its data with a refusal retrying cannot fix", () => {
    const refusal = new ApiError(403, "team_sso_required", "Use SSO.")
    expect(loadState({ data: {}, error: refusal, errorUpdateCount: 1 })).toBe("failed")
  })

  test("gives up on a read that is never answered, just after the console's own deadline", async () => {
    expect(usageTimeoutMs).toBeLessThanOrEqual(12_000)
    const asked: number[] = []
    AbortSignal.timeout = (ms: number) => {
      asked.push(ms)
      return realTimeout(ms === usageTimeoutMs ? 5 : ms)
    }
    globalThis.fetch = ((_: string, init: RequestInit) =>
      new Promise<Response>((_, reject) => {
        init.signal!.addEventListener("abort", () => reject(init.signal!.reason))
      })) as unknown as typeof fetch
    const observer = new QueryObserver(client(), usageSinceQuery("personal", "2026-12-01T00:00:00.000Z"))
    const result = await observer.refetch()
    expect(asked).toContain(usageTimeoutMs)
    expect((result.error as ApiError).code).toBe("timeout")
    expect(loadState(result)).toBe("failed")
  }, 2_000)

  test("shows the failure with a retry, then that it is retrying, in place of placeholders", () => {
    const failed = renderToStaticMarkup(
      <LoadError what="bandwidth" error={new ApiError(503, "unavailable", "Try again.")} retry={() => {}} />,
    )
    expect(failed).toContain("Couldn’t load bandwidth.")
    expect(failed).toContain("Retry")
    expect(renderToStaticMarkup(<LoadError what="bandwidth" error={null} retry={() => {}} />)).toContain("Retrying…")
  })

  test("the allowance split offers a retry instead of placeholders once it has failed", () => {
    const split = { byPath: undefined, retry: () => {}, retrying: false }
    const failed = renderToStaticMarkup(<AllowanceLegend split={{ ...split, state: "failed" }} />)
    expect(failed).toContain("Couldn’t load the split.")
    expect(failed).toContain("Retry")
    expect(failed).not.toContain("animate-pulse")
    expect(renderToStaticMarkup(<AllowanceLegend split={{ ...split, state: "loading" }} />)).toContain("animate-pulse")
  })

  test("a replaced result does not redraw on a refresh that changed nothing", async () => {
    const observer = new QueryObserver(client(), { queryKey: ["same"], queryFn: () => 1 })
    await observer.refetch()
    expect(
      withFields(observer.trackResult(observer.getCurrentResult()), { data: undefined, isPending: true }).isPending,
    ).toBe(true)
    void observer.trackResult(observer.getCurrentResult()).data
    let draws = 0
    const stop = observer.subscribe(() => draws++)
    await observer.refetch()
    stop()
    expect(draws).toBe(0)
  })
})
