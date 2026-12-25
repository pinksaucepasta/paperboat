import { expect, test } from "bun:test"
import { reachLabel } from "@/lib/machine-reach"

test("a machine seen through one rule says what you may use on it", () => {
  expect(reachLabel({ ports: "8080", exit_node: false, services: [] })).toBe("Port 8080")
  expect(reachLabel({ ports: "22,8000-8100", exit_node: true, services: ["nas"] })).toBe(
    "Ports 22, 8000-8100 · nas · Exit node",
  )
  expect(reachLabel({ ports: "", exit_node: false, services: [] })).toBe("Recordings")
})
