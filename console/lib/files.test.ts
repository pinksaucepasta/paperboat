import { afterEach, expect, test } from "bun:test"
import {
  displayRequestFiles,
  inboxFrom,
  inboxNames,
  inboxSize,
  liveNames,
  pickHost,
  sendForLater,
  sendInboxFile,
  sendInboxFileToPhone,
  sharedTooLarge,
  shareNewFiles,
  storedNames,
  teamMachineCarries,
  waitingText,
  type InboxFile,
  type InboxRequest,
} from "@/lib/files"
import { pickedFolder } from "@/lib/folder-upload"
import { inboxBasename } from "@/lib/terminal/inbox-upload"
import type { MachineChannels } from "@/lib/terminal/machine-channel"

const item = (id: string, name: string): InboxFile => ({ id, name, size: 1, received_at: "2026-11-11T00:00:00Z" })
const file = { name: "report.html", size: 100 } as File

test("a row says who sent it as far as the machine knows", () => {
  expect(inboxFrom({ sender_name: "Ana", sender_machine: "laptop" })).toBe("From Ana on laptop")
  expect(inboxFrom({ sender_name: "Ana" })).toBe("From Ana") // from a browser
  expect(inboxFrom({ sender_machine: "laptop" })).toBe("From laptop")
  expect(inboxFrom({})).toBe("")
})

/** The three calls, recording how they were used. */
function steps(options: { receipt?: string; items?: InboxFile[]; uploadFails?: string } = {}) {
  const calls = { upload: [] as string[][], shared: [] as unknown[], canceled: 0 }
  const upload = (
    machine: { id: string },
    workspace: string,
    files: File[],
    onProgress: (p: { transferredBytes: number; totalBytes: number }) => void,
  ) => {
    calls.upload.push([machine.id, workspace, ...files.map((entry) => entry.name)])
    onProgress({ transferredBytes: 50, totalBytes: 100 })
    return {
      done: options.uploadFails
        ? Promise.reject(new Error(options.uploadFails))
        : Promise.resolve([options.receipt ?? "/home/u/Downloads/Paperboat/report.html"]),
      cancel: () => void calls.canceled++,
    }
  }
  const list = async () => ({ total: 1, items: options.items ?? [item("file_1", "report.html")] })
  const share = async (
    machineId: string,
    fileIds: string[],
    input: { access: string; hours: number; workspace: string },
  ) => {
    calls.shared.push([machineId, ...fileIds, input])
    return "tunnel_1"
  }
  return { calls, steps: { upload, list, share } as unknown as NonNullable<Parameters<typeof shareNewFiles>[2]> }
}
const input = {
  machine: { id: "machine_1" },
  workspace: "personal",
  files: [file],
  access: "private" as const,
  hours: 8,
}

test("a new file goes into the machine's Inbox, then that Inbox file is shared with the chosen defaults", async () => {
  const { calls, steps: fake } = steps()
  const fractions: number[] = []
  const result = await shareNewFiles(input, (fraction) => fractions.push(fraction), fake).done
  expect(result).toBe("tunnel_1")
  expect(calls.upload).toEqual([["machine_1", "personal", "report.html"]])
  expect(calls.shared).toEqual([["machine_1", "file_1", { access: "private", hours: 8, workspace: "personal" }]])
  expect(fractions).toEqual([0.5])
})

test("the Inbox file is found under the name the machine gave it, not the uploaded one", async () => {
  const { calls, steps: fake } = steps({
    receipt: "C:\\Users\\u\\Downloads\\Paperboat\\report (2).html",
    items: [item("file_old", "report.html"), item("file_new", "report (2).html")],
  })
  await shareNewFiles(input, () => undefined, fake).done
  expect(calls.shared).toEqual([["machine_1", "file_new", { access: "private", hours: 8, workspace: "personal" }]])
})

test("a file missing from the Inbox or a failed upload is a sentence, and nothing is shared", async () => {
  const missing = steps({ items: [item("other", "other.txt")] })
  await expect(shareNewFiles(input, () => undefined, missing.steps).done).rejects.toThrow(/isn’t in its Inbox yet/)
  expect(missing.calls.shared).toEqual([])
  const failed = steps({ uploadFails: "The browser terminal limit is reached." })
  await expect(shareNewFiles(input, () => undefined, failed.steps).done).rejects.toThrow(/browser terminal limit/)
  expect(failed.calls.shared).toEqual([])
})

test("several files and folders become one link", async () => {
  const { calls, steps: fake } = steps({
    items: [item("old", "photos"), item("folder", "photos (2)"), item("page", "report.html")],
  })
  const upload = () => ({ done: Promise.resolve(["/x/photos (2)", "/x/report.html"]), cancel() {} })
  const files = [{ name: "photos", size: 1 } as File, file]
  await shareNewFiles({ ...input, files }, () => undefined, { ...fake, upload }).done
  expect(calls.shared).toEqual([
    ["machine_1", "folder", "page", { access: "private", hours: 8, workspace: "personal" }],
  ])
})

test("files too large together for one link are refused in the server's words", () => {
  const files = [{ size: 1_500_000 }, { size: 600_000 }]
  expect(sharedTooLarge(files, 2 ** 21)).toBe("Up to 2 MB can be shared as one link. Send more with pb send.")
  expect(sharedTooLarge(files, 2_100_000)).toBeUndefined()
  expect(sharedTooLarge(files, undefined)).toBeUndefined()
})

test("a packed folder counts by its files, not by the tar around them", async () => {
  const chosen = Object.defineProperty(new File(["x".repeat(100)], "a.txt"), "webkitRelativePath", {
    value: "docs/a.txt",
  }) as File
  // Stands in for the Go side: one 512-byte header.
  const layout = JSON.stringify({ name: "docs", renamed: false, order: [0], headers: [512] })
  const [folder] = await pickedFolder([chosen], async () => ({
    packFolder: async () => ({ layout, data: new Uint8Array(512) }),
  }))
  expect(folder.size).toBeGreaterThan(100)
  expect(sharedTooLarge([folder], 100)).toBeUndefined()
  expect(sharedTooLarge([folder], 99)).toBeDefined()
})

test("canceling cancels the upload", () => {
  const { calls, steps: fake } = steps()
  shareNewFiles(input, () => undefined, fake).cancel()
  expect(calls.canceled).toBe(1)
})

const homelab = { id: "machine_1", alias: "homelab" }
const laptop = { id: "machine_2", label: "laptop" }
/** Runs one send against the machine's answers in turn (the last one repeats) and says what the page did. */
async function sendTo(answers: unknown[], upload: { fails?: Error; sourceFails?: boolean } = {}) {
  const log = {
    asked: [] as { send_id?: string; poll?: boolean }[],
    updates: [] as unknown[],
    piped: [] as unknown[],
    uploads: [] as unknown[],
    released: 0,
  }
  const steps = {
    request: async (_machine: string, _workspace: string, ask: { send_id?: string; poll?: boolean }) => {
      log.asked.push(ask)
      const answer = answers.length > 1 ? answers.shift() : answers[0]
      if (answer instanceof Error) throw answer
      return answer
    },
    piped: (source: unknown) => {
      log.piped.push(source)
      return { failure: () => (upload.sourceFails ? new Error("gone") : undefined), cancel: () => void log.released++ }
    },
    upload: (
      ...[to, workspace, files, onProgress]: [{ id: string }, string, unknown[], (progress: object) => void]
    ) => {
      log.uploads.push([to.id, workspace, files.length])
      onProgress({ transferredBytes: 1, totalBytes: 4 })
      return { done: upload.fails ? Promise.reject(upload.fails) : Promise.resolve([]), cancel: () => undefined }
    },
    wait: async () => undefined,
  } as unknown as Parameters<typeof sendInboxFile>[5]
  const failed = await sendInboxFile(
    homelab,
    "personal",
    item("file_1", "report.pdf"),
    laptop,
    (update) => log.updates.push(update),
    steps,
  ).done.then(
    () => undefined,
    (error: Error) => error.message,
  )
  return { ...log, failed }
}
const starting = { state: "starting", sent: 0, size: 100 }
const sending = { state: "sending", sent: 50, size: 100 }

test("a machine signed in as the person sends its own file; the page starts it once and only follows it", async () => {
  const sent = await sendTo([starting, sending, new Error("lost"), { state: "sent", sent: 100, size: 100 }])
  expect(sent.failed).toBeUndefined()
  expect(sent.updates).toEqual([{ fraction: 0 }, { by: "machine", fraction: 0.5 }, { by: "machine", fraction: 0.5 }])
  expect(new Set(sent.asked.map((ask) => ask.send_id)).size).toBe(1)
  expect(sent.asked.map((ask) => !!ask.poll)).toEqual([false, true, true, true])
  expect(sent.asked[0]).toMatchObject({ action: "inbox-send", file_id: "file_1", machine_id: "machine_2" })
  expect(sent.uploads).toEqual([])
  expect((await sendTo([sending, new Error("lost")])).failed).toMatch(/look in laptop’s Inbox/)
})

test("a machine signed in as somebody else or not at all leaves the file to the page, which pipes the named content", async () => {
  const sent = await sendTo([starting, { state: "not_signed_in", sent: 0, size: 7, etag: "e1", sha256: "s1" }])
  expect(sent.failed).toBeUndefined()
  expect(sent.piped).toEqual([
    {
      machineId: "machine_1",
      workspace: "personal",
      file: { ...item("file_1", "report.pdf"), size: 7 },
      etag: "e1",
      sha256: "s1",
    },
  ])
  expect(sent.uploads).toEqual([["machine_2", "personal", 1]])
  expect(sent.updates.slice(-2)).toEqual([
    { by: "page", fraction: 0 },
    { by: "page", fraction: 0.25 },
  ])
  expect(sent.released).toBe(1)
})

test("closing the page stops only what the page carries", async () => {
  const closed = async (answer: object) => {
    const log = { asks: 0, uploadsCanceled: 0, released: 0 }
    let fail: (error: Error) => void = () => undefined
    let close = () => undefined as void
    const steps = {
      request: async () => (log.asks++, answer),
      piped: () => ({ failure: () => undefined, cancel: () => void log.released++ }),
      upload: () => {
        setTimeout(() => close(), 0)
        return {
          done: new Promise((_, reject) => (fail = reject)),
          cancel: () => (log.uploadsCanceled++, fail(new Error("Upload canceled."))),
        }
      },
      wait: async () => close(),
    } as unknown as Parameters<typeof sendInboxFile>[5]
    const send = sendInboxFile(homelab, "personal", item("file_1", "report.pdf"), laptop, () => undefined, steps)
    close = send.cancel
    await send.done.catch(() => undefined)
    return log
  }
  expect(await closed(sending)).toEqual({ asks: 2, uploadsCanceled: 0, released: 0 }) // the machine was told nothing: it goes on
  expect(await closed({ state: "not_signed_in", sent: 0, size: 7, etag: "e1", sha256: "s1" })).toEqual({
    asks: 1,
    uploadsCanceled: 1,
    released: 1,
  })
})

test("a refusal or a failure never changes the way of a send", async () => {
  for (const error of ["machine_offline", "authentication_required", undefined]) {
    const failed = await sendTo([sending, { state: "failed", sent: 50, size: 100, error }])
    expect(failed.failed).toBeTruthy()
    expect(failed.uploads).toEqual([])
  }
  const refused = await sendTo([new Error("You do not have access to this machine's files.")])
  expect([refused.failed, refused.uploads]).toEqual(["You do not have access to this machine's files.", []])
  const notSignedIn = { state: "not_signed_in", sent: 0, size: 7, etag: "e1", sha256: "s1" }
  expect((await sendTo([notSignedIn], { fails: new Error("laptop is offline.") })).failed).toBe("laptop is offline.")
  expect((await sendTo([notSignedIn], { fails: new Error("x"), sourceFails: true })).failed).toMatch(
    /report.pdf couldn’t be read from homelab/,
  )
})

test("Inbox paths of either kind give the file name", () => {
  expect(inboxBasename("/home/u/Downloads/Paperboat/a b (2).txt")).toBe("a b (2).txt")
  expect(inboxBasename("C:\\Users\\u\\Downloads\\Paperboat\\a.txt")).toBe("a.txt")
  expect(inboxBasename("plain.txt")).toBe("plain.txt")
})

test("a share dialog pinned to a machine never hosts on another", () => {
  const hosts = ["canary-a", "peer-host"]
  expect(pickHost(hosts, (host) => host === "peer-host", true)).toBe("peer-host")
  expect(pickHost(["canary-a"], (host) => host === "peer-host", true)).toBeUndefined()
  expect(pickHost(hosts, (host) => host === "gone", false)).toBe("canary-a")
})

const request = (extra: Partial<InboxRequest>) =>
  ({ stored: false, total_bytes: 0, ...extra }) as unknown as InboxRequest

test("a request shows its number of files until a machine names them", () => {
  const files = [
    { basename: "a.txt", size: 10, sha256: "x" },
    { basename: "b.txt", size: 20, sha256: "y" },
  ]
  expect(displayRequestFiles(request({ file_count: 2 }))).toEqual({ title: "2 files", more: 0, encrypted: false })
  expect(displayRequestFiles(request({ file_count: 2, total_bytes: 30 }), files)).toEqual({
    title: "a.txt",
    more: 1,
    encrypted: false,
  })
})

test("a stored request has no names: one file reads 'Encrypted file', several say how many", () => {
  expect(displayRequestFiles(request({ stored: true, file_count: 1 }))).toEqual({
    title: "Encrypted file",
    more: 0,
    encrypted: true,
  })
  expect(displayRequestFiles(request({ stored: true, file_count: 3 }))).toEqual({
    title: "3 encrypted files",
    more: 0,
    encrypted: true,
  })
})

test("a person's machine names live requests; a list that is not what the sender declared says so", async () => {
  const rows = [
    request({ request_id: "r1", file_count: 1, total_bytes: 10 }),
    request({ request_id: "r2", file_count: 2, total_bytes: 10 }),
    request({ request_id: "r3", file_count: 1, total_bytes: 1 }),
  ]
  const lists = rows.map(({ request_id }) => ({
    request_id,
    manifest_digest: "d",
    sealed_manifest: "c2VhbGVk",
    sealed_key: "a2V5",
    writer_public: "dw==",
  }))
  const grant = (machine_id: string, from: typeof lists) => ({
    machine_id,
    lists: from,
    credential: `signed ${machine_id}`,
    expires_at: "",
    environment_id: "e",
    machine_generation: 1,
    access_session_id: "s",
  })
  const asked: unknown[] = []
  const names = await liveNames(rows, "personal", {
    grants: async (ids) => (asked.push(ids), [grant("m1", lists.slice(0, 2)), grant("m2", lists.slice(2))]),
    request: (async (machine: string, _workspace: string, ask: unknown) => {
      asked.push(ask)
      if (machine === "m2") throw new Error("offline")
      return {
        lists: ["r1", "r2", "r3", "foreign"].map((request_id) => ({
          request_id,
          files: [{ basename: "a\u202etxt.exe", size: request_id === "r3" ? 1 : 10, sha256: "x" }],
        })),
      }
    }) as MachineChannels["request"],
  })
  expect(asked.slice(0, 2)).toEqual([
    ["r1", "r2", "r3"],
    { action: "terminal-details", lists: lists.slice(0, 2), grant: "signed m1" },
  ])
  const opened = [{ basename: "atxt.exe", size: 10, sha256: "x" }]
  expect(names).toEqual({ r1: opened, r2: opened })
  expect(displayRequestFiles(rows[0], names.r1).title).toBe("atxt.exe")
  expect(displayRequestFiles(rows[1], names.r2)).toEqual({
    title: "2 files declared, but the file list differs",
    more: 0,
    encrypted: false,
  })
  expect(displayRequestFiles(request({ file_count: 1, total_bytes: 1 }), opened).title).toBe(
    "1 file declared, but the file list differs",
  )
})

test("an unlocked vault names a stored request only through this account's grant", async () => {
  const named = [{ basename: "plan.pdf", size: 2048, sha256: "aa" }]
  const rows = [
    request({
      stored: true,
      request_id: "stored_granted",
      file_count: 1,
      total_bytes: 2048,
      sealed_manifest: "c2VhbGVk",
      manifest_digest: "d1",
    }),
    request({
      stored: true,
      request_id: "stored_no_grant",
      file_count: 1,
      total_bytes: 10,
      sealed_manifest: "c2VhbGVk",
      manifest_digest: "d2",
    }),
    request({
      stored: true,
      request_id: "stored_wrong_size",
      file_count: 1,
      total_bytes: 99,
      sealed_manifest: "c2VhbGVk",
      manifest_digest: "d3",
    }),
    request({ request_id: "live", file_count: 1, sealed_manifest: "c2VhbGVk" }),
  ]
  const asked: string[][] = []
  const opened: unknown[] = []
  const names = await storedNames(rows, {
    grants: async (ids) => {
      asked.push(ids)
      return ["stored_granted", "stored_wrong_size", "foreign"].map((id) => ({
        request_id: id,
        sealed: "Z3JhbnQ=",
        writer_public: "d3JpdGVy",
      }))
    },
    open: async (manifests) => {
      opened.push(...manifests)
      return { stored_granted: named, stored_wrong_size: named }
    },
  })
  expect(asked).toEqual([["stored_granted", "stored_no_grant", "stored_wrong_size"]])
  expect(opened).toEqual([
    {
      request_id: "stored_granted",
      manifest_digest: "d1",
      sealed_manifest: "c2VhbGVk",
      grant: "Z3JhbnQ=",
      writer_public: "d3JpdGVy",
    },
    {
      request_id: "stored_wrong_size",
      manifest_digest: "d3",
      sealed_manifest: "c2VhbGVk",
      grant: "Z3JhbnQ=",
      writer_public: "d3JpdGVy",
    },
  ])
  expect(names).toEqual({ stored_granted: named, stored_wrong_size: named })
  expect(displayRequestFiles(rows[2], names.stored_wrong_size).title).toBe("1 file declared, but the file list differs")
  expect(displayRequestFiles(rows[0], names.stored_granted)).toEqual({ title: "plan.pdf", more: 0, encrypted: false })
  expect(displayRequestFiles(rows[1], names.stored_no_grant).encrypted).toBe(true)
  expect(
    await storedNames([rows[3]], {
      grants: async () => {
        throw new Error("asked for a live row")
      },
      open: async () => ({}),
    }),
  ).toEqual({})
})

test("new files for an offline computer go through one of the person's machines, which deletes its copy", async () => {
  const sent: unknown[] = []
  const steps = {
    upload: () => ({ done: Promise.resolve(["/home/me/Downloads/Paperboat/a (2).txt", "/x/b.txt"]), cancel() {} }),
    list: async () => ({ items: [item("file_a", "a.txt"), item("file_a2", "a (2).txt"), item("file_b", "b.txt")] }),
    send: (from: { id: string }, workspace: string, file: InboxFile, to: unknown) => {
      sent.push([from.id, workspace, file.id, to])
      return { done: file.id === "file_b" ? Promise.reject(new Error("offline")) : Promise.resolve(), cancel() {} }
    },
  } as unknown as Parameters<typeof sendForLater>[4]
  const files = [
    { name: "a.txt", size: 3 },
    { name: "b.txt", size: 4 },
  ] as File[]
  const progress: number[][] = []
  const to = { id: "mach_laptop", label: "laptop", holderId: "mach_nas" }
  const failed = await sendForLater(
    { id: "mach_home", alias: "homelab" },
    "personal",
    files,
    1,
    steps,
  )(to, (bytes, done) => progress.push([bytes, done])).done.catch((error) => error)
  // The name the machine gave the file is the one sent, and what went before the failure counts as sent.
  expect(sent).toEqual([
    ["mach_home", "personal", "file_a2", { ...to, remove: true }],
    ["mach_home", "personal", "file_b", { ...to, remove: true }],
  ])
  expect(failed.message).toBe("offline")
  expect(failed.filesDone).toBe(1)
  expect(progress).toEqual([[7, 1]])
  // Without the machine's word on the name, an older file of the same name is neither sent nor deleted.
  sent.length = 0
  const unnamed = { ...steps, upload: () => ({ done: Promise.resolve([]), cancel() {} }) } as unknown as typeof steps
  const lost = await sendForLater(
    { id: "mach_home", alias: "homelab" },
    "personal",
    files,
    1,
    unnamed,
  )(to, () => undefined).done.catch((error) => error)
  expect(lost.message).toContain("Send it from there.")
  expect(sent).toEqual([])
})

test("files for several offline computers are uploaded once and deleted with the last send, unless one failed", async () => {
  const run = async (fails: string) => {
    const calls: string[] = []
    const steps = {
      upload: () => (calls.push("upload"), { done: Promise.resolve(["/x/a.txt", "/x/b.txt"]), cancel() {} }),
      list: async () => ({ items: [item("a", "a.txt"), item("b", "b.txt")] }),
      send: (_from: unknown, _workspace: string, file: InboxFile, to: { id: string; remove: boolean }) => {
        const call = `${to.id} ${file.id}`
        calls.push(to.remove ? `${call} remove` : call)
        return { done: call === fails ? Promise.reject(new Error("full")) : Promise.resolve(), cancel() {} }
      },
    } as unknown as Parameters<typeof sendForLater>[4]
    const files = [
      { name: "a.txt", size: 3 },
      { name: "b.txt", size: 4 },
    ] as File[]
    const send = sendForLater({ id: "mach_home", alias: "homelab" }, "personal", files, 2, steps)
    for (const id of ["one", "two"])
      await send({ id, label: id, holderId: "mach_home" }, () => undefined).done.catch(() => undefined)
    return calls
  }
  expect(await run("")).toEqual(["upload", "one a", "one b", "two a remove", "two b remove"])
  expect(await run("one b")).toEqual(["upload", "one a", "one b", "two a remove", "two b"])
})

test("a waiting send says what it waits for", () => {
  const request = (values: Partial<InboxRequest>) =>
    waitingText({ status: "approved", held_machine_name: "nas", ...values } as InboxRequest, "laptop")
  expect(request({ waiting: "destination_offline" })).toBe(
    "Waiting on nas for laptop. nas must be on when laptop comes back.",
  )
  expect(request({ waiting: "destination_starting" })).toBe("Waiting on nas until Paperboat has started on laptop.")
  expect(request({ waiting: "holder_signed_out" })).toContain("Run pb login there.")
  expect(request({ stored: true })).toBe("Waiting in storage for laptop.")
  expect(request({ stored: true, status: "completed" })).toBeUndefined()
  expect(request({})).toBeUndefined()
})

test("several files and folders go by their number, one by its name, and a folder is as large as what it holds", () => {
  const folder: InboxFile = { ...item("d1", "photos"), folder: true, items: 1000, size: 0 }
  expect(inboxNames([folder])).toBe("photos")
  expect(inboxNames([item("f1", "a.txt"), item("f2", "b.txt")])).toBe("2 files")
  expect(inboxNames([folder, folder])).toBe("2 folders")
  expect(inboxNames([folder, item("f1", "a.txt")])).toBe("2 files and folders")
  expect(inboxSize(folder)).toBe("1,000+ items")
  expect(inboxSize({ size: 0, folder: true, items: 1 })).toBe("1 item")
})

test("a folder on a machine that is not signed in as the person is not carried by the page", async () => {
  const uploads: unknown[] = []
  const steps = {
    request: async () => ({ state: "not_signed_in", sent: 0, size: 5 }),
    upload: () => uploads.push(1),
    wait: async () => undefined,
  } as unknown as Parameters<typeof sendInboxFile>[5]
  const send = sendInboxFile(
    homelab,
    "personal",
    { ...item("d1", "photos"), folder: true },
    laptop,
    () => undefined,
    steps,
  )
  await expect(send.done).rejects.toThrow(/Run pb login there/)
  expect(uploads).toEqual([])
})

test("a team's machine carries files for the team's computers and teammates', not for one's own", () => {
  expect(teamMachineCarries({ owner_team_id: "team-1", owner_account: "me" }, "me")).toBe(true)
  expect(teamMachineCarries({ owner_account: "mate" }, "me")).toBe(true)
  expect(teamMachineCarries({ owner_account: "me" }, "me")).toBe(false)
  expect(teamMachineCarries({}, "me")).toBe(false)
})

const real = { fetch: globalThis.fetch, window: globalThis.window }
afterEach(() => void Object.assign(globalThis, real))

test("leaving the page asks while a machine copies a file for a phone, and no longer", async () => {
  const page = new EventTarget()
  const asks = () => !page.dispatchEvent(new Event("beforeunload", { cancelable: true }))
  const asked: boolean[] = []
  let fails = false
  globalThis.window = page as never
  globalThis.fetch = (() => {
    asked.push(asks())
    if (fails) return Promise.reject(new Error("offline"))
    return Promise.resolve(
      Response.json({ data: { delivery_id: "dlv_1", machine_id: "mach_1", copying: asked.length === 1 } }),
    )
  }) as unknown as typeof fetch
  await sendInboxFileToPhone("mach_1", "file_1", "app_1", "personal")
  expect(asked).toEqual([true, true])
  expect(asks()).toBe(false)
  fails = true
  await sendInboxFileToPhone("mach_1", "file_1", "app_1", "personal").then(
    () => expect.unreachable(),
    () => {},
  )
  expect(asks()).toBe(false)
})
