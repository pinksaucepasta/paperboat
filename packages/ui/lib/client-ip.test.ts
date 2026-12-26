import { describe, expect, test } from "bun:test"
import { createHmac } from "node:crypto"
import { consoleClientIpHeaders } from "./client-ip"

describe("consoleClientIpHeaders (G-02)", () => {
  test("signs the visitor IP with the shared key", () => {
    const got = consoleClientIpHeaders(
      new Headers({ "x-forwarded-for": "198.51.100.7, 10.0.0.1" }),
      "k",
      1_800_000_000_000,
    )
    const mac = createHmac("sha256", "k").update("198.51.100.7|1800000000").digest("hex")
    expect(got).toEqual({
      "x-paperboat-client-ip": "198.51.100.7",
      "x-paperboat-client-ip-signature": `1800000000.${mac}`,
    })
  })
  test("sends nothing without a key or a valid IP", () => {
    expect(
      consoleClientIpHeaders(new Headers({ "x-forwarded-for": "198.51.100.7", "user-agent": "Safari" }), "k")[
        "user-agent"
      ],
    ).toBe("Safari")
    expect(consoleClientIpHeaders(new Headers({ "x-forwarded-for": "198.51.100.7" }), "")).toEqual({})
    expect(consoleClientIpHeaders(new Headers({ "x-forwarded-for": "not-an-ip" }), "k")).toEqual({})
    expect(consoleClientIpHeaders(new Headers(), "k")).toEqual({})
  })
})
