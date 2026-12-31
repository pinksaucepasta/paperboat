import { expect, test } from "bun:test"
import type { Capture } from "./feed"
import { isSigned, isStale, schemeOf, sign, unsignable, type Scheme } from "./signature"

const bytes = (text: string) => new TextEncoder().encode(text)

test("GitHub's own example", async () => {
  // docs.github.com, Validating webhook deliveries: "Testing the webhook payload validation".
  const headers = {
    "X-Hub-Signature-256": ["sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"],
  }
  expect(schemeOf(headers)).toBe("github")
  expect(await isSigned("github", headers, bytes("Hello, World!"), "It's a Secret to Everybody")).toBe(true)
  expect(await isSigned("github", headers, bytes("Hello, World?"), "It's a Secret to Everybody")).toBe(false)
})

test("Standard Webhooks' own example, under both names", async () => {
  // The example of the specification's reference libraries.
  const secret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
  const body = bytes('{"test": 2432232314}')
  const values = ["msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="]
  for (const prefix of ["Webhook", "Svix"]) {
    const headers = Object.fromEntries(
      ["Id", "Timestamp", "Signature"].map((name, index) => [`${prefix}-${name}`, [values[index]]]),
    )
    expect(schemeOf(headers)).toBe("standard")
    expect(await isSigned("standard", headers, body, secret)).toBe(true)
    expect(await isSigned("standard", { ...headers, [`${prefix}-Id`]: ["other"] }, body, secret)).toBe(false)
    expect(isStale("standard", headers, 1614265330_000 + 200_000)).toBe(false)
    expect(isStale("standard", headers, 1614265330_000 + 400_000)).toBe(true)
  }
  expect(schemeOf({ "webhook-signature": ["v1a,abc"] })).toBeUndefined()
  expect(isSigned("standard", {}, body, "whsec_%%")).rejects.toThrow("isn’t a Standard Webhooks secret")
})

test("a request signed again is valid, and only for its body", async () => {
  const headers: Record<Scheme, Record<string, string[]>> = {
    stripe: { "Stripe-Signature": ["t=1,v1=00,v0=00"] },
    github: { "X-Hub-Signature-256": ["sha256=00"], "X-Hub-Signature": ["sha1=00"] },
    standard: { "Svix-Id": ["msg_1"], "Svix-Timestamp": ["1"], "Svix-Signature": ["v1,AA=="] },
  }
  for (const scheme of ["stripe", "github", "standard"] as const) {
    const secret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
    const signed = {
      ...headers[scheme],
      ...(await sign(scheme, headers[scheme], bytes("{}"), secret, 1_800_000_000_000)),
    }
    expect(Object.keys(signed)).toEqual(Object.keys(headers[scheme]))
    expect(await isSigned(scheme, signed, bytes("{}"), secret)).toBe(true)
    expect(await isSigned(scheme, signed, bytes("{ }"), secret)).toBe(false)
    expect(await isSigned(scheme, signed, bytes("{}"), "whsec_AAAA")).toBe(false)
    expect(isStale(scheme, signed, 1_800_000_000_000)).toBe(false)
  }
})

test("a body that isn’t here as it was signed is not checked", () => {
  const capture = { request_headers: {}, request_body: "{}", request_bytes: 2, request_body_state: "complete" }
  const why = (over: object) => unsignable({ ...capture, ...over } as Capture)
  expect(why({})).toBeUndefined()
  expect(why({ request_body: "", request_bytes: 0 })).toBeUndefined()
  expect(why({ request_body_state: "truncated" })).toContain("start of the body")
  expect(why({ request_body: undefined, request_body_state: "dropped" })).toContain("wasn’t kept")
  expect(why({ request_headers: { "Content-Encoding": ["gzip"] } })).toContain("compressed")
})
