import { expect, test } from "bun:test"
import { configFromEnv, configScript } from "./runtime-config"

test("only the named public settings leave the environment", () => {
  expect(JSON.parse(JSON.stringify(configFromEnv({ STATUS_ADMIN_TOKEN: "never-sent" })))).toEqual({})
  expect(configFromEnv({}).sentryDsn).toBeUndefined()
  const rate = (raw: string | undefined) => configFromEnv({ PAPERBOAT_SENTRY_TRACES_SAMPLE_RATE: raw }).sentryTracesSampleRate
  expect([rate(undefined), rate(" "), rate("0.25")]).toEqual([undefined, undefined, 0.25])
  for (const bad of ["abc", "-1", "1.5", "NaN"]) expect(rate(bad)).toBe(0)
  const dsn = (raw: string) => configFromEnv({ PAPERBOAT_SENTRY_DSN: raw }).sentryDsn
  expect(dsn("https://publickey@sentry.example.test/1")).toBe("https://publickey@sentry.example.test/1")
  for (const bad of ["http://k@sentry.example.test/1", "https://k:secret@sentry.example.test/1", "sentry"]) expect(dsn(bad)).toBeUndefined()
})

test("the browser script holds the settings and no value can leave its string", () => {
  const script = configScript({ sentryDsn: "</script>\u2028\u2029" })
  expect(script).not.toMatch(/[<\u2028\u2029]/)
  const window: { __PB_CONFIG__?: unknown } = {}
  new Function("window", script)(window)
  expect(window.__PB_CONFIG__).toEqual({ sentryDsn: "</script>\u2028\u2029" })
})
