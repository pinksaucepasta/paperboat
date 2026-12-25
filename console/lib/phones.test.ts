import { describe, expect, test } from "bun:test"
import { machineSearchQuery, machinesQuery, type Machine } from "@/lib/api"
import { isPhone, phoneSystem, waitingFiles, type PhoneMachine } from "@/lib/phones"

const computer = { id: "machine_1", alias: "nas", platform: "linux" } as Machine
const phone = {
  id: "machine_2",
  alias: "Ada's Pixel",
  platform: "android",
  phone: {
    os_version: "16",
    signed_in_at: "2026-12-01T00:00:00Z",
    waiting_files: 1,
    waiting_bytes: 5,
    waiting_on: ["nas"],
    waiting: [
      {
        id: "delivery_1",
        machine_id: "machine_1",
        machine_name: "nas",
        file_count: 1,
        total_bytes: 5,
        expires_at: "2026-12-08T00:00:00Z",
      },
    ],
  },
} as PhoneMachine

describe("phones in the machine list", () => {
  test("a list to pick a machine for a terminal, port or folder from has no phones", () => {
    const page = { items: [phone, computer], total: 2 } as never
    for (const query of [machinesQuery("personal"), machineSearchQuery("personal", "a")])
      expect(query.select!(page).items.map((machine) => machine.id)).toEqual(["machine_1"])
  })

  test("a phone is told from a computer by what it carries, not by its id", () => {
    expect([phone, computer].map(isPhone)).toEqual([true, false])
    expect(phoneSystem(phone)).toBe("Android 16")
    expect(waitingFiles(phone)).toBe("1 file")
  })
})
