import { describe, expect, test } from "bun:test"
import { formatDate, formatTimeZoneHint, viewerFrom } from "@/lib/format"

describe("dates in the viewer's zone and locale", () => {
  test("a cookie zone and an Accept-Language make a viewer; anything unusable makes none", () => {
    expect(viewerFrom("Asia/Kolkata", "en-GB,en;q=0.9")).toEqual({ zone: "Asia/Kolkata", locale: "en-GB" })
    expect(viewerFrom("Not/AZone", "en-GB")).toBeUndefined()
    expect(viewerFrom(undefined, "en-GB")).toEqual({ zone: "UTC", locale: "en-GB" })
    expect(viewerFrom("UTC", null)).toBeUndefined()
  })

  test("the same instant reads as the viewer's local day, not UTC's", () => {
    // 20:00 UTC on Nov 17 is already Nov 18 in Kolkata (UTC+5:30).
    const iso = "2026-11-17T20:00:00Z"
    expect(formatDate(iso, "day", { zone: "Asia/Kolkata", locale: "en-GB" })).toBe("18 Nov")
    expect(formatDate(iso, "day", { zone: "UTC", locale: "en-US" })).toBe("Nov 17")
  })

  test("datetime-local time zone hint covers half-hour zones, summer time, UTC, and empty values", () => {
    const winter = Date.parse("2026-01-15T12:00:00Z")
    expect(formatTimeZoneHint("2026-01-15T17:30", winter, "Asia/Kolkata", "en-IN")).toBe("Your time (IST, UTC+5:30)")
    expect(formatTimeZoneHint("2026-01-15T17:30", winter, "Asia/Kolkata", "en-US")).toBe("Your time (UTC+5:30)")
    expect(formatTimeZoneHint("2026-01-15T12:00", winter, "America/New_York", "en-US")).toBe("Your time (EST, UTC-5)")
    expect(formatTimeZoneHint("2026-07-15T12:00", winter, "America/New_York", "en-US")).toBe("Your time (EDT, UTC-4)")
    expect(formatTimeZoneHint("2026-01-15T12:00", winter, "Europe/Berlin", "en-GB")).toBe("Your time (CET, UTC+1)")
    expect(formatTimeZoneHint("2026-07-15T12:00", winter, "Europe/Berlin", "en-GB")).toBe("Your time (CEST, UTC+2)")
    expect(formatTimeZoneHint("2026-01-15T12:00", winter, "UTC", "en-US")).toBe("Your time (UTC)")
    expect(formatTimeZoneHint("", Date.parse("2026-07-15T12:00:00Z"), "America/New_York", "en-US")).toBe(
      "Your time (EDT, UTC-4)",
    )
  })
})
