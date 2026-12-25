/**
 * A folder chosen in the browser as one file to upload: the tar pb send makes of a folder, which the machine unpacks into a
 * folder of the same name in its Inbox (cli/internal/filetransfer/folder.go). The tar is a Blob of headers and the chosen files,
 * so nothing is read before it is sent.
 */

/** The most files and folders one sent folder holds (transfername.MaxFolderEntries). */
const maxEntries = 100_000

const folders = new WeakSet<Blob>()
/** Whether a file to upload is a packed folder. */
export const isFolder = (file: object) => folders.has(file as Blob)

type Member = { path: string; file?: File }

const encoder = new TextEncoder()
const block = 512
const padding = (size: number) => new Uint8Array((block - (size % block)) % block)

function header(name: Uint8Array, size: number, type: string): Uint8Array<ArrayBuffer> {
  const bytes = new Uint8Array(block)
  const put = (text: string, at: number) => bytes.set(encoder.encode(text), at)
  bytes.set(name.subarray(0, 100))
  put(type === "5" ? "0000755" : "0000644", 100)
  put("0000000", 108)
  put("0000000", 116)
  // Eleven octal digits hold 8 GiB; a larger size is in the record before this header.
  put((size < 8 ** 11 ? size : 0).toString(8).padStart(11, "0"), 124)
  put("00000000000", 136)
  put("        ", 148)
  put(type, 156)
  put("ustar\u000000", 257)
  const sum = bytes.reduce((total, byte) => total + byte, 0)
  put(`${sum.toString(8).padStart(6, "0")}\u0000 `, 148)
  return bytes
}

/** One PAX record: "<its own length> key=value\n". */
function record(key: string, value: string) {
  const rest = encoder.encode(` ${key}=${value}\n`).length
  let length = rest
  while (length !== rest + String(length).length) length = rest + String(length).length
  return `${length} ${key}=${value}\n`
}

/** The tar's parts for one entry. A long or non-ASCII path and a size over 8 GiB go into a PAX record, as Go writes them. */
function entry({ path, file }: Member): BlobPart[] {
  const name = file ? path : `${path}/`
  const size = file?.size ?? 0
  const bytes = encoder.encode(name)
  const parts: BlobPart[] = []
  let records = ""
  if (bytes.length > 100 || bytes.length !== name.length) records += record("path", name)
  if (size >= 8 ** 11) records += record("size", String(size))
  if (records) {
    const data = encoder.encode(records)
    parts.push(header(encoder.encode("PaxHeaders.0/entry"), data.length, "x"), data, padding(data.length))
  }
  parts.push(header(bytes, size, file ? "0" : "5"))
  if (file) parts.push(file, padding(size))
  return parts
}

/** Packs `members`, whose paths are slash-separated inside the folder; every folder comes before what is in it. */
export function packFolder(name: string, members: Member[]): File {
  if (members.length > maxEntries)
    throw new Error(`${name} holds more than 100,000 files and folders. Send a part of it, or a zip.`)
  const packed = new File([...members.flatMap(entry), new Uint8Array(2 * block)], name)
  folders.add(packed)
  return packed
}

/** The folder a person chose in a file field with `webkitdirectory`. Browsers name only files there: empty folders are lost. */
export function pickedFolder(files: File[]): File | undefined {
  const name = files[0]?.webkitRelativePath.split("/")[0]
  if (!name) return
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
  return packFolder(name, [...members.values()])
}

async function membersOf(folder: FileSystemDirectoryEntry, above = "", members: Member[] = []): Promise<Member[]> {
  const reader = folder.createReader()
  for (;;) {
    // A reader answers a part at a time and ends with nothing.
    const entries = await new Promise<FileSystemEntry[]>((resolve, reject) => reader.readEntries(resolve, reject))
    if (!entries.length) return members
    for (const one of entries) {
      const path = above + one.name
      if (members.length > maxEntries) return members // packFolder refuses it
      if (one.isDirectory) {
        members.push({ path })
        await membersOf(one as FileSystemDirectoryEntry, `${path}/`, members)
      } else {
        const file = await new Promise<File>((resolve, reject) => (one as FileSystemFileEntry).file(resolve, reject))
        members.push({ path, file })
      }
    }
  }
}

/** What was dropped: the files, and each folder as one packed file. Call it in the drop event, which is when it can be read. */
export async function droppedFiles(data: DataTransfer | null): Promise<File[]> {
  const items = Array.from(data?.items ?? []).filter((item) => item.kind === "file")
  const dropped = items.map((item) => ({ entry: item.webkitGetAsEntry?.(), file: item.getAsFile() }))
  if (!dropped.some(({ entry }) => entry?.isDirectory)) return Array.from(data?.files ?? [])
  const files = await Promise.all(
    dropped.map(async ({ entry, file }) =>
      entry?.isDirectory ? packFolder(entry.name, await membersOf(entry as FileSystemDirectoryEntry)) : file,
    ),
  )
  return files.filter((file) => file !== null)
}
