import { afterEach, describe, expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { LaptopIcon, MonitorIcon } from "@phosphor-icons/react/dist/ssr"
import { DEVICE_ICONS, DeviceIcon } from "@/components/device-icon"
import { sampleFor } from "@/lib/api-sample"
import { updateMachine } from "@/lib/api"
import { automaticLabel, DEVICE_KINDS, DEVICE_LOGOS, deviceLabel } from "@/lib/device-type"

// The one list of ids is the server's (shared/devicetype); a server test keeps its OpenAPI enum equal to it.
const serverIds = [
  ...readFileSync(new URL("../../shared/devicetype/devicetype.go", import.meta.url), "utf8").matchAll(
    /^\t[A-Za-z]+\s+= "([a-z-]+)"/gm,
  ),
].map((match) => match[1])

describe("device types", () => {
  test("the server lists twelve ids and the console has an icon and a label for each", () => {
    expect(serverIds).toHaveLength(12)
    expect(Object.keys(DEVICE_ICONS).sort()).toEqual([...serverIds].sort())
    expect([...DEVICE_KINDS, ...DEVICE_LOGOS].map((type): string => type.id)).toEqual(serverIds)
    for (const id of serverIds) expect(deviceLabel(id)).not.toBe("")
  })

  test("an empty or unknown type shows the neutral icon", () => {
    for (const type of ["", null, undefined, "toaster", "constructor"])
      expect(DeviceIcon({ type }).type).toBe(MonitorIcon)
    expect(DeviceIcon({ type: "laptop" }).type).toBe(LaptopIcon)
  })

  test("Automatic names what the daemon detected, when it did", () => {
    expect(automaticLabel("raspberry-pi")).toBe("Automatic (Raspberry Pi)")
    expect(automaticLabel("")).toBe("Automatic")
  })
})

describe("saving a device type", () => {
  const realFetch = globalThis.fetch
  afterEach(() => {
    globalThis.fetch = realFetch
  })
  const sent = async (patch: Parameters<typeof updateMachine>[1]) => {
    let request: { url: string; method?: string; body?: string } | undefined
    globalThis.fetch = (async (url: string, init?: RequestInit) => {
      request = { url, method: init?.method, body: init?.body as string }
      return Response.json({ data: sampleFor("PATCH /v1/machines/{machine_id}") })
    }) as unknown as typeof fetch
    await updateMachine("mach_1", patch)
    return request
  }

  test("a chosen type is sent alone, as the override", async () => {
    const request = await sent({ device_type: "mac-studio" })
    expect(request).toMatchObject({ url: "/api/v1/machines/mach_1", method: "PATCH" })
    expect(JSON.parse(request!.body!)).toEqual({ device_type: "mac-studio" })
  })

  test("Automatic is sent as an empty type", async () => {
    expect(JSON.parse((await sent({ device_type: "" }))!.body!)).toEqual({ device_type: "" })
  })

  test("a rename sends only the name", async () => {
    expect(JSON.parse((await sent({ alias: "studio" }))!.body!)).toEqual({ alias: "studio" })
  })
})
