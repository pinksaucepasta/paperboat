import { afterEach, expect, test } from "bun:test"

const { createPreview, operationResource } = await import("@/lib/tunnels")
const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})

const json = (status: number, data: unknown) =>
  new Response(JSON.stringify({ data }), { status, headers: { "content-type": "application/json" } })
const noWait = async () => {}
const op = (resource_id: string) => ({
  schema: "paperboat.preview-tunnel/v1", kind: "operation", id: "op_1", resource_kind: "preview_lease", resource_id,
  phase: "connecting", state: "running", progress: 10, retrying: false, correlation_id: "support_1",
  created_at: "2026-11-28T15:23:20Z", updated_at: "2026-11-28T15:23:20Z",
})

// P9: a machine's first preview answered 202 with an operation that did not name its preview yet
// (resource_id ""); the dialog took "" as no preview and never showed it live.
test("an accepted create whose operation names no preview yet reads the operation for it", async () => {
  const seen: string[] = []
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = String(input)
    seen.push(url)
    if (url.includes("/operations/op_1"))
      return json(200, op(seen.length > 2 ? "preview_1" : ""))
    return json(202, op(""))
  }) as unknown as typeof fetch
  const id = await createPreview({ machineId: "machine_1", workspace: "personal", port: 18088, access: "public", hours: 1 })
  expect(id).toBe("preview_1")
  expect(seen.some((u) => u.includes("/operations/op_1"))).toBe(true)
})

test("an operation that already names its preview needs no read", async () => {
  expect(await operationResource({ kind: "operation", id: "op_2", resource_id: "preview_2" }, noWait)).toBe("preview_2")
})

test("a failed operation is an error, not a preview", async () => {
  await expect(operationResource({ kind: "operation", id: "op_3", resource_id: "", state: "failed" }, noWait)).rejects.toThrow()
})
