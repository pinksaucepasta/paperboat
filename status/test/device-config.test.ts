// The probe device's example config (tools/probe/device/status.example.json) names only units the page decides.
import { test } from "node:test"
import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { catalog, unitIds } from "../lib/store.ts"

const example = JSON.parse(readFileSync(new URL("../../tools/probe/device/status.example.json", import.meta.url), "utf8")) as {
  vantage: string; checks: { unit: string }[]; steps: Record<string, string>
}

test("the device's example config reports as a declared vantage, and every unit it feeds exists", () => {
  assert.ok(catalog.vantages.includes(example.vantage))
  const known = unitIds({ ...catalog, components: catalog.components })
  for (const unit of [...example.checks.map((c) => c.unit), ...Object.values(example.steps)]) assert.ok(known.has(unit), unit)
})

test("every device unit of the catalog is fed by the device's checks or steps, and the device feeds no unit the Worker decides", () => {
  const device = new Set([...example.checks.map((c) => c.unit), ...Object.values(example.steps)])
  const mine = catalog.components.flatMap((c) => c.units).filter((u) => u.vantage === example.vantage).map((u) => u.id)
  for (const unit of mine) assert.ok(device.has(unit), `${unit} has no feeder in status.example.json`)
  for (const unit of device) assert.ok(mine.includes(unit), `${unit} is fed by the device but decided by another vantage`)
})
