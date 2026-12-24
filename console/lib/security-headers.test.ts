import { expect, test } from "bun:test"
import config from "../next.config"

test("every page refuses framing and runs, loads and posts only what the console needs", async () => {
  const everywhere = (await config.headers!()).find((rule) => rule.source === "/:path*")!
  const header = (name: string) => everywhere.headers.find((h) => h.key === name)?.value
  expect(header("X-Frame-Options")).toBe("DENY")
  expect(header("X-Content-Type-Options")).toBe("nosniff")
  // no-referrer would send "Origin: null" with the sign-out and tunnel sign-in forms, which both check it.
  expect(header("Referrer-Policy")).toBe("strict-origin")
  const policy = Object.fromEntries(
    header("Content-Security-Policy")!
      .split("; ")
      .map((d) => [d.split(" ")[0], d.split(" ").slice(1)]),
  )
  expect(policy["default-src"]).toEqual(["'self'"])
  expect(policy["frame-ancestors"]).toEqual(["'none'"])
  expect(policy["base-uri"]).toEqual(["'none'"])
  expect(policy["object-src"]).toEqual(["'none'"])
  expect(policy["script-src"]).toContain("'wasm-unsafe-eval'")
  expect(policy["script-src"].filter((source) => !source.startsWith("'"))).toEqual([])
  expect(policy["connect-src"]).toEqual(["'self'", "https:", "wss:"])
  // The GitHub card shows the account's picture from GitHub.
  expect(policy["img-src"]).toContain("https:")
  expect(policy["worker-src"]).toEqual(["'self'", "blob:"])
})
