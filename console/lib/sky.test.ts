import { expect, test } from "bun:test"
import { litMoon, moonPhase, skyAt } from "@/lib/sky"

test("the sun is up by day and the moon and stars by night", () => {
  const noon = skyAt(12)
  expect([noon.sun.up, noon.moon.opacity, noon.stars]).toEqual([true, 0, 0])
  const night = skyAt(23)
  expect([night.sun.up, night.moon.opacity, night.stars]).toEqual([false, 1, 1])
})

test("the colours blend and every hour has them", () => {
  expect(skyAt(12.5).top).toBe("#3476da")
  expect(skyAt(0).top).toBe(skyAt(23.99).top)
  for (let hour = 0; hour < 24; hour += 0.25) expect(skyAt(hour).top).toMatch(/^#[0-9a-f]{6}$/)
})

test("the moon has the day's phase", () => {
  // A full moon and a new moon of 2026.
  expect(moonPhase(new Date("2026-01-03T10:00:00Z"))).toBeCloseTo(0.5, 1)
  const young = moonPhase(new Date("2026-01-18T20:00:00Z"))
  expect(Math.min(young, 1 - young)).toBeLessThan(0.05)
  expect(litMoon(0.25)).toStartWith("M16 1A15 15 0 0 1 16 31A")
})
