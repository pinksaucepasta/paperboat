import { afterEach, expect, test } from "bun:test"
import { cancelPhoneSend } from "@/lib/api"
import { removeBucket } from "@/lib/team-bucket"
import { deleteAccessKey } from "@/lib/tunnels"

const realFetch = globalThis.fetch
afterEach(() => void (globalThis.fetch = realFetch))

test("a delete the server answers 204, without a body, is a success", async () => {
  const sent: (string | undefined)[] = []
  globalThis.fetch = (async (_: string, init: RequestInit) => {
    sent.push(init.method)
    return new Response(null, { status: 204 })
  }) as unknown as typeof fetch
  await deleteAccessKey("tunnel_1", "key_1")
  await cancelPhoneSend("machine_1", "delivery_1")
  await removeBucket()
  expect(sent).toEqual(["DELETE", "DELETE", "DELETE"])
})
