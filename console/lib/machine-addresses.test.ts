import { expect, test } from "bun:test"

import { phoneAddress } from "./machine-addresses"

test("a phone IP keeps the last two numbers and the port, and is never made up", () => {
  expect(phoneAddress("127.100.3.7")).toBe("100.127.3.7")
  expect(phoneAddress("127.100.1.1:25565")).toBe("100.127.1.1:25565")
  for (const other of [undefined, "", "127.0.0.1", "192.168.1.5", "127.100.0.5", "127.100.128.1", "127.100.1.255"])
    expect(phoneAddress(other)).toBeUndefined()
})
