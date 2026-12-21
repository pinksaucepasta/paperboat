import { expect, test } from "bun:test"
import { machineQuery, machinesQuery } from "@/lib/api"

test("the whole machine list is read less often than one machine's presence", () => {
  expect(machineQuery("m1").refetchInterval).toBe(3_000)
  expect(machinesQuery("personal").refetchInterval).toBe(15_000)
})
