import { expect, test } from "bun:test"
import { displayRequestFiles, pickHost, shareNewFile, storedNames, type InboxFile, type InboxRequest } from "@/lib/files"
import { inboxBasename } from "@/lib/terminal/inbox-upload"

const item = (id: string, name: string): InboxFile => ({ id, name, size: 1, received_at: "2026-11-11T00:00:00Z" })
const file = { name: "report.html", size: 100 } as File

/** The three calls, recording how they were used. */
function steps(options: { receipt?: string; items?: InboxFile[]; uploadFails?: string } = {}) {
  const calls = { upload: [] as string[][], shared: [] as unknown[], canceled: 0 }
  const upload = (machine: { id: string }, workspace: string, files: File[], onProgress: (p: { transferredBytes: number; totalBytes: number }) => void) => {
    calls.upload.push([machine.id, workspace, ...files.map((entry) => entry.name)])
    onProgress({ transferredBytes: 50, totalBytes: 100 })
    return {
      done: options.uploadFails ? Promise.reject(new Error(options.uploadFails)) : Promise.resolve([options.receipt ?? "/home/u/Paperboat/Inbox/report.html"]),
      cancel: () => void calls.canceled++,
    }
  }
  const list = async () => ({ total: 1, items: options.items ?? [item("file_1", "report.html")] })
  const share = async (machineId: string, fileId: string, input: { access: string; hours: number; workspace: string }) => {
    calls.shared.push([machineId, fileId, input])
    return "preview_1"
  }
  return { calls, steps: { upload, list, share } as unknown as NonNullable<Parameters<typeof shareNewFile>[2]> }
}
const input = { machine: { id: "machine_1" }, workspace: "personal", file, access: "private" as const, hours: 8 }

test("a new file goes into the machine's Inbox, then that Inbox file is shared with the chosen defaults", async () => {
  const { calls, steps: fake } = steps()
  const fractions: number[] = []
  const result = await shareNewFile(input, (fraction) => fractions.push(fraction), fake).done
  expect(result).toBe("preview_1")
  expect(calls.upload).toEqual([["machine_1", "personal", "report.html"]])
  expect(calls.shared).toEqual([["machine_1", "file_1", { access: "private", hours: 8, workspace: "personal" }]])
  expect(fractions).toEqual([0.5])
})

test("the Inbox file is found under the name the machine gave it, not the uploaded one", async () => {
  const { calls, steps: fake } = steps({
    receipt: "C:\\Users\\u\\Paperboat Inbox\\report (2).html",
    items: [item("file_old", "report.html"), item("file_new", "report (2).html")],
  })
  await shareNewFile(input, () => undefined, fake).done
  expect(calls.shared).toEqual([["machine_1", "file_new", { access: "private", hours: 8, workspace: "personal" }]])
})

test("a file missing from the Inbox or a failed upload is a sentence, and nothing is shared", async () => {
  const missing = steps({ items: [item("other", "other.txt")] })
  await expect(shareNewFile(input, () => undefined, missing.steps).done).rejects.toThrow(/isn't in its Inbox yet/)
  expect(missing.calls.shared).toEqual([])
  const failed = steps({ uploadFails: "Your plan's browser terminal limit is reached." })
  await expect(shareNewFile(input, () => undefined, failed.steps).done).rejects.toThrow(/browser terminal limit/)
  expect(failed.calls.shared).toEqual([])
})

test("canceling cancels the upload", () => {
  const { calls, steps: fake } = steps()
  shareNewFile(input, () => undefined, fake).cancel()
  expect(calls.canceled).toBe(1)
})

test("Inbox paths of either kind give the file name", () => {
  expect(inboxBasename("/home/u/Paperboat/Inbox/a b (2).txt")).toBe("a b (2).txt")
  expect(inboxBasename("C:\\Users\\u\\Paperboat Inbox\\a.txt")).toBe("a.txt")
  expect(inboxBasename("plain.txt")).toBe("plain.txt")
})

test("a share dialog pinned to a machine never hosts on another", () => {
  const hosts = ["canary-a", "peer-host"]
  expect(pickHost(hosts, (host) => host === "peer-host", true)).toBe("peer-host")
  expect(pickHost(["canary-a"], (host) => host === "peer-host", true)).toBeUndefined()
  expect(pickHost(hosts, (host) => host === "gone", false)).toBe("canary-a")
})

const request = (extra: Partial<InboxRequest>) => ({ files: [], total_bytes: 0, ...extra }) as unknown as InboxRequest

test("a live request shows its first name, how many more, and the sum of the file sizes", () => {
  const files = [
    { basename: "a.txt", size: 10, sha256: "x" },
    { basename: "b.txt", size: 20, sha256: "y" },
  ]
  expect(displayRequestFiles(request({ files }))).toEqual({ title: "a.txt", more: 1, totalBytes: 30, encrypted: false })
})

test("a stored request has no names: one file reads 'Encrypted file', several say how many, size is total_bytes", () => {
  expect(displayRequestFiles(request({ file_count: 1, total_bytes: 2048 }))).toEqual({
    title: "Encrypted file",
    more: 0,
    totalBytes: 2048,
    encrypted: true,
  })
  expect(displayRequestFiles(request({ file_count: 3, total_bytes: 9000, sealed_manifest: "AAAA" }))).toEqual({
    title: "3 encrypted files",
    more: 0,
    totalBytes: 9000,
    encrypted: true,
  })
})

test("an unlocked vault names a stored request only through this account's grant and the server's count and size", async () => {
  const named = [{ basename: "plan.pdf", size: 2048, sha256: "aa" }]
  const rows = [
    request({ request_id: "stored_granted", file_count: 1, total_bytes: 2048, sealed_manifest: "c2VhbGVk", manifest_digest: "d1" }),
    request({ request_id: "stored_no_grant", file_count: 1, total_bytes: 10, sealed_manifest: "c2VhbGVk", manifest_digest: "d2" }),
    request({ request_id: "stored_wrong_size", file_count: 1, total_bytes: 99, sealed_manifest: "c2VhbGVk", manifest_digest: "d3" }),
    request({ request_id: "live", files: [{ basename: "a.txt", size: 1, sha256: "x" }] }),
  ]
  const asked: string[][] = []
  const opened: unknown[] = []
  const names = await storedNames(rows, {
    grants: async (ids) => {
      asked.push(ids)
      return ["stored_granted", "stored_wrong_size", "foreign"].map((id) => ({ request_id: id, sealed: "Z3JhbnQ=", writer_public: "d3JpdGVy" }))
    },
    open: async (manifests) => {
      opened.push(...manifests)
      return { stored_granted: named, stored_wrong_size: named }
    },
  })
  expect(asked).toEqual([["stored_granted", "stored_no_grant", "stored_wrong_size"]])
  expect(opened).toEqual([
    { request_id: "stored_granted", manifest_digest: "d1", sealed_manifest: "c2VhbGVk", grant: "Z3JhbnQ=", writer_public: "d3JpdGVy" },
    { request_id: "stored_wrong_size", manifest_digest: "d3", sealed_manifest: "c2VhbGVk", grant: "Z3JhbnQ=", writer_public: "d3JpdGVy" },
  ])
  expect(names).toEqual({ stored_granted: named })
  expect(displayRequestFiles(rows[0], names.stored_granted)).toEqual({ title: "plan.pdf", more: 0, totalBytes: 2048, encrypted: false })
  expect(displayRequestFiles(rows[1], names.stored_no_grant).encrypted).toBe(true)
  expect(await storedNames([rows[3]], { grants: async () => { throw new Error("asked for a live row") }, open: async () => ({}) })).toEqual({})
})
