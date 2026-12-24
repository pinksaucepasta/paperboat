import { describe, expect, test } from "bun:test"
import { FilePasteUploader } from "@/lib/terminal/file-paste"
import type { BrowserTerminalAPI } from "@/lib/terminal/browser-terminal-wasm"

const sha256 = "a".repeat(64)

/** A machine that takes one small file and answers with `finalState` once the batch is completed. */
function machine(finalState: string) {
  const creates: Record<string, unknown>[] = []
  let offset = 0
  const file = new File(["hello"], "photo.jpg")
  const transfer = (state: string) => ({
    transfer_id: "t1",
    basename: file.name,
    size: file.size,
    sha256,
    committed_offset: offset,
    state,
  })
  const api = {
    hashFile: async () => ({ sha256 }),
    fileRequest: async (_: string, payload: Record<string, unknown>) => {
      switch (payload.action) {
        case "policy":
          return { result: { policy: { max_batch_files: 10, automatic_max_batch_bytes: 1_000_000 } } }
        case "create":
          creates.push(payload)
          return { result: { transfers: [transfer("created")] } }
        case "get":
          return { result: { transfer: transfer(offset === file.size ? finalState : "created") } }
        default:
          return { result: { transfer: transfer(finalState) } }
      }
    },
    uploadFile: async () => {
      offset = file.size
      return { result: { offset, done: true } }
    },
  } as unknown as BrowserTerminalAPI
  return { api, creates, file }
}

describe("uploading for an app", () => {
  test("names the app in the create request and is done once the machine holds the file (pending, no Inbox path)", async () => {
    const host = machine("pending")
    const uploader = new FilePasteUploader(
      () => ({ api: host.api, connectionID: "c1" }),
      () => undefined,
    )
    await uploader.upload([host.file], "app_phone")
    expect(host.creates[0].app_id).toBe("app_phone")
    expect(uploader.receipts).toEqual([])
  })

  test("an upload for the Inbox names no app and is not done until the machine published the file to a path", async () => {
    const host = machine("pending")
    const uploader = new FilePasteUploader(
      () => ({ api: host.api, connectionID: "c1" }),
      () => undefined,
    )
    await expect(uploader.upload([host.file])).rejects.toMatchObject({ code: "invalid_response" })
    expect("app_id" in host.creates[0]).toBe(false)
  })
})
