import { expect, test } from "bun:test"
import { trafficBreakdown } from "@/lib/api"

const path = (mode: "direct" | "relay" | "edge", hosting: "none" | "managed" | "self_hosted", bytes: number) => ({
  mode,
  hosting,
  upload_bytes: bytes,
  download_bytes: bytes,
})
const totals = {
  upload_bytes: 100,
  download_bytes: 100,
  by_path: [
    path("direct", "none", 30),
    path("relay", "managed", 20),
    path("relay", "self_hosted", 10),
    path("edge", "managed", 25),
  ],
}

test("the parts always add up to the total: what no path explains is shown, not dropped", () => {
  const { upload, download, byPath } = trafficBreakdown(totals, "all")
  expect(byPath).toEqual({ direct: 60, relay: 60, edge: 50, other: 30 })
  expect(byPath.direct + byPath.relay + byPath.edge + byPath.other).toBe(upload + download)
})

test("a source counts only its own relays and edges, never direct traffic", () => {
  expect(trafficBreakdown(totals, "managed")).toEqual({
    upload: 45,
    download: 45,
    byPath: { direct: 0, relay: 40, edge: 50, other: 0 },
  })
  expect(trafficBreakdown(totals, "self_hosted").byPath).toEqual({ direct: 0, relay: 20, edge: 0, other: 0 })
})
