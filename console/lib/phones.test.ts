import { describe, expect, test } from "bun:test"
import { machineSearchQuery, machinesQuery, type Machine } from "@/lib/api"
import { isPhone, phoneSendWords, phonesInterval, phoneSystem, waitingFiles, type PhoneMachine } from "@/lib/phones"
import { presenceInterval } from "@/lib/presence"

const computer = { id: "machine_1", alias: "nas", platform: "linux" } as Machine
const phone = {
  id: "machine_2",
  alias: "Ada's Pixel",
  platform: "android",
  app: {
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
        machine_online: true,
        overdue: false,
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

  test("the phones are read every 3 s while a send waits, so its row goes by itself", () => {
    const query = (items: Machine[]) => ({ queryKey: ["machines", "personal"], state: { data: { items } } })
    expect(phonesInterval(query([phone]))).toBe(3_000)
    // Without one the page's usual pace, which other things on the page (and in other tests) change.
    expect(phonesInterval(query([computer]))).toBe(presenceInterval(query([computer])))
  })

  test("a send says it is on its way, then that it waits for the phone or the machine that keeps it", () => {
    const send = phone.app.waiting[0]!
    const pixel = { alias: "Pixel", online: true }
    expect(phoneSendWords(pixel, send)).toBe("Sending to Pixel")
    expect(phoneSendWords({ ...pixel, online: false }, send)).toBe("Waiting for Pixel")
    expect(phoneSendWords(pixel, { ...send, overdue: true })).toBe("Waiting for Pixel")
    expect(phoneSendWords(pixel, { ...send, overdue: true, machine_online: false })).toBe(
      "Waiting for nas to come online",
    )
  })
})
