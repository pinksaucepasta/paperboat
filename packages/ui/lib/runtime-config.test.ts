import { expect, test } from "bun:test"
import { configFromEnv, configScript } from "./runtime-config"

test("only the named public settings leave the environment", () => {
  const config = configFromEnv({
    PAPERBOAT_CONSOLE_CLIENT_IP_KEY: "never-sent",
    PAPERBOAT_POSTHOG_KEY: "phc_test",
    PAPERBOAT_POSTHOG_HOST: "https://analytics.example.test",
    PAPERBOAT_DOCS_URL: "https://docs.example.test/start",
    PAPERBOAT_SUPPORT_EMAIL: "help@example.test",
    PAPERBOAT_STATUS_URL: "https://status.example.test",
  })
  expect(JSON.parse(JSON.stringify(config))).toEqual({
    posthogKey: "phc_test",
    posthogHost: "https://analytics.example.test",
    docsUrl: "https://docs.example.test/start",
    supportEmail: "help@example.test",
    statusUrl: "https://status.example.test",
  })
  const bad = configFromEnv({
    PAPERBOAT_DOCS_URL: "javascript:alert(1)",
    PAPERBOAT_SUPPORT_EMAIL: "a@example.test?bcc=x@y.test",
    PAPERBOAT_SITE_URL: "https://www.example.test",
    PAPERBOAT_STATUS_URL: "http://status.example.test",
  })
  expect(JSON.parse(JSON.stringify(bad))).toEqual({})
  expect(configFromEnv({}).sentryDsn).toBeUndefined()
  const rate = (raw: string | undefined) =>
    configFromEnv({ PAPERBOAT_SENTRY_TRACES_SAMPLE_RATE: raw }).sentryTracesSampleRate
  expect([rate(undefined), rate(" "), rate("0.25")]).toEqual([undefined, undefined, 0.25])
  for (const bad of ["abc", "-1", "1.5", "NaN"]) expect(rate(bad)).toBe(0)
  const dsn = (raw: string) => configFromEnv({ PAPERBOAT_SENTRY_DSN: raw }).sentryDsn
  expect(dsn("https://publickey@sentry.example.test/1")).toBe("https://publickey@sentry.example.test/1")
  for (const bad of ["http://k@sentry.example.test/1", "https://k:secret@sentry.example.test/1", "sentry"])
    expect(dsn(bad)).toBeUndefined()
})

test("the browser script holds the settings and no value can leave its string", () => {
  const script = configScript({ sentryDsn: "</script>\u2028\u2029" })
  expect(script).not.toMatch(/[<\u2028\u2029]/)
  const window: { __PB_CONFIG__?: unknown } = {}
  new Function("window", script)(window)
  expect(window.__PB_CONFIG__).toEqual({ sentryDsn: "</script>\u2028\u2029" })
})

test("a self-hosted server marks the page, our cloud does not", () => {
  const mark = (raw?: string) => {
    const document = { documentElement: { dataset: {} as Record<string, string | undefined> } }
    new Function("window", "document", configScript(configFromEnv({ PAPERBOAT_SELF_HOSTED: raw })))({}, document)
    return document.documentElement.dataset.selfHosted
  }
  expect([mark("true"), mark("no"), mark()]).toEqual(["", undefined, undefined])
})
