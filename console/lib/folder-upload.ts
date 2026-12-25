import { loadBrowserTerminal, type BrowserTerminalAPI, type PipedFile } from "@/lib/terminal/browser-terminal-wasm"

/**
 * A folder chosen in the browser as one file to upload: the tar pb send makes of a folder, which the machine unpacks into a
 * folder of the same name in its Inbox. Go lays it out (cli/cmd/browserterminal-wasm/folder.go) by pb send's rules; the tar
 * is a Blob of its headers and the chosen files, so no file is read before it is sent.
 */

/** Reading stops past the most files and folders one send carries (transfername.MaxFolderEntries); Go refuses it then. */
const maxEntries = 100_000

type Member = { path: string; file?: File }
/** The terminal worker, which holds the Go side; a test hands in its own. */
type Load = () => Promise<Pick<BrowserTerminalAPI, "packFolder">>
type Layout = { name: string; renamed: boolean; order: number[]; headers: number[] }

const folders = new WeakMap<object, { name: string; members: Member[] }>()
/** Whether a file to upload is a packed folder. */
export const isFolder = (file: object) => folders.has(file)
/** The bytes of a file, or of a packed folder's files without the tar around them: what the server's limits count. */
export const contentSize = (file: { size: number }) =>
  folders.get(file)?.members.reduce((sum, member) => sum + (member.file?.size ?? 0), 0) ?? file.size

/** "3 files", "1 folder", or "3 items" when there are both. */
export function countItems(items: (File | { folder?: boolean })[]) {
  const found = items.filter((item) => ("folder" in item && item.folder) || isFolder(item)).length
  const noun = !found ? "file" : found === items.length ? "folder" : "item"
  return `${items.length} ${noun}${items.length === 1 ? "" : "s"}`
}

/** `members` name every folder inside, with slash-separated paths, in any order. */
async function pack(name: string, members: Member[], platform: string, load: Load) {
  const answer = await (
    await load()
  ).packFolder({
    platform,
    name,
    paths: members.map(({ path }) => path),
    sizes: members.map(({ file }) => file?.size ?? -1),
  })
  if ("error" in answer) throw new Error(answer.message)
  const layout = JSON.parse(answer.layout) as Layout
  const parts: BlobPart[] = []
  let at = 0
  layout.order.forEach((index, position) => {
    parts.push(answer.data.subarray(at, (at += layout.headers[position])))
    const { file } = members[index]
    if (file) parts.push(file, new Uint8Array((512 - (file.size % 512)) % 512))
  })
  const packed = new File([...parts, new Uint8Array(1024)], layout.name)
  folders.set(packed, { name, members })
  return { packed, renamed: layout.renamed }
}

/** The files as a machine of `platform` can store them: a folder's names are changed for it as pb send does, or it is refused. */
export const filesFor = <T extends File | PipedFile>(
  platform: string,
  files: T[],
  load: Load = loadBrowserTerminal,
): Promise<(T | File)[]> =>
  Promise.all(
    files.map(async (file) => {
      const folder = folders.get(file)
      if (!folder) return file
      const { packed, renamed } = await pack(folder.name, folder.members, platform, load)
      return renamed ? packed : file // the same file is hashed once for all machines
    }),
  )

/**
 * The folder a person chose in a file field with `webkitdirectory`. Browsers name only files there: empty folders are lost. A
 * phone's browser may show its file picker instead: then these are its files.
 */
export async function pickedFolder(files: File[], load: Load = loadBrowserTerminal): Promise<File[]> {
  const name = files[0]?.webkitRelativePath?.split("/")[0]
  if (!name) return files
  const members = new Map<string, Member>()
  for (const file of files) {
    const parts = file.webkitRelativePath.split("/").slice(1)
    for (let depth = 1; depth < parts.length; depth++) {
      const path = parts.slice(0, depth).join("/")
      if (!members.has(path)) members.set(path, { path })
    }
    const path = parts.join("/")
    members.set(path, { path, file })
  }
  return [(await pack(name, [...members.values()], "", load)).packed]
}

const fileOf = (entry: FileSystemEntry) =>
  new Promise<File>((resolve, reject) =>
    (entry as FileSystemFileEntry).file(resolve, () =>
      reject(new Error(`${entry.fullPath.slice(1)} can’t be read. Check that you may open it. Nothing was sent.`)),
    ),
  )

async function membersOf(root: FileSystemDirectoryEntry): Promise<Member[]> {
  const members: Member[] = []
  const open = [{ folder: root, above: "" }]
  for (const { folder, above } of open) {
    const reader = folder.createReader()
    for (;;) {
      // A reader answers at most 100 at a time and ends with nothing.
      const entries = await new Promise<FileSystemEntry[]>((resolve, reject) =>
        reader.readEntries(resolve, () =>
          reject(new Error(`${root.name}/${above} can’t be read. Check that you may open it. Nothing was sent.`)),
        ),
      )
      if (!entries.length) break
      const files = await Promise.all(entries.map((entry) => (entry.isDirectory ? undefined : fileOf(entry))))
      entries.forEach((entry, index) => {
        const path = above + entry.name
        members.push({ path, file: files[index] })
        if (entry.isDirectory) open.push({ folder: entry as FileSystemDirectoryEntry, above: `${path}/` })
      })
      if (members.length > maxEntries) return members
    }
  }
  return members
}

/**
 * What was dropped or pasted, in order: the files, and each folder as one packed file. Call it in the event itself, which is
 * the only time it can be read.
 */
export async function droppedFiles(
  data: Pick<DataTransfer, "files" | "items"> | null,
  load: Load = loadBrowserTerminal,
): Promise<File[]> {
  const items = Array.from(data?.items ?? []).filter((item) => item.kind === "file")
  const found = items.map((item) => ({ entry: item.webkitGetAsEntry?.(), file: item.getAsFile() }))
  const rest = Array.from(data?.files ?? [])
  const files = await Promise.all(
    found.map(async ({ entry, file }) =>
      entry?.isDirectory
        ? (await pack(entry.name, await membersOf(entry as FileSystemDirectoryEntry), "", load)).packed
        : file,
    ),
  )
  const taken = files.filter((file) => file !== null)
  return taken.length ? taken : rest
}
