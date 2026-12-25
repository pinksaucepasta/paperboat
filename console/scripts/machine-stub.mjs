// The machine's side of the encrypted channel (lib/terminal/machine-channel.ts) for browser checks on a stub control plane, which
// never sees these answers in production either: the stub's API issues `machineTicket`, and `stubMachines` puts a stand-in for the
// browser's encryption worker into the page that answers in the machine's place.
const root = { root_key_id: "key_stub", fingerprint: "0".repeat(64) }

/** The API's answer to POST machines/{id}/browser-ticket. */
export const machineTicket = (machine_id) => ({
  stream_url: "wss://edge.example.test/v1/browser-terminal",
  edge_node_id: "edge_stub",
  subprotocols: ["paperboat.browser-terminal.e2ee.v1", "pb-ticket.stub"],
  expires_at: new Date(Date.now() + 30_000).toISOString(),
  role: "machine",
  machine_id,
  owner_account_id: "usr_1",
  root_public_key: "stub",
  root_key_id: root.root_key_id,
  root_fingerprint: root.fingerprint,
})

/** `inbox`: the files each machine lists (`{ id, name, size, received_at }`), by machine id. A file reads as `content[id]`, else as zeros.
 *  A folder has `folder: true` and `children`, its own entries in the order listed, and `left_out: true` when it holds links. Every
 *  entry at any depth has its own id, which every call takes. A folder reads as `<name>.zip`. A send to another machine arrives at once.
 *  `terminals`: what each machine says about its terminals, by machine id and terminal id, after `delay` ms;
 *  `sends`: the files (`{ basename, size, sha256 }`) of sends to the account's machines, by request id. */
export const stubMachines = (context, answers) =>
  context.route("**/terminal/browser-terminal-worker.js*", (route) =>
    route.fulfill({
      contentType: "text/javascript",
      body: `(${worker})(${JSON.stringify(answers)}, ${JSON.stringify(root)})`,
    }),
  )

// Runs in the page's worker: only its arguments are in scope.
function worker({ inbox = {}, content = {}, terminals = {}, sends = {}, delay = 0 }, root) {
  const machines = new Map()
  let last = 0
  const missing = { error: "inbox_file_not_found", message: "This file is no longer in the Inbox." }
  const find = (files, id) => {
    for (const file of files) {
      const found = file.id === id ? file : file.children && find(file.children, id)
      if (found) return found
    }
  }
  const without = (files, id) =>
    files
      .filter((file) => file.id !== id)
      .map((file) => {
        if (!file.children) return file
        const children = without(file.children, id)
        return { ...file, children, items: file.items === undefined ? undefined : children.length }
      })
  const listed = (files) => files.map((file) => ({ ...file, children: undefined, left_out: undefined }))
  const methods = {
    ready: () => null,
    createIdentity: () => ({ id: `identity_${++last}`, public_key_sha256: "0".repeat(64) }),
    inspectRoot: () => root,
    connect: ([, config], callbackID) => {
      const connection_id = `connection_${++last}`
      machines.set(connection_id, config.machine_id)
      setTimeout(
        () =>
          self.postMessage({
            type: "events",
            callbackID,
            batch: { id: 1, events: [{ type: "state", connection_id, state: "connected" }] },
          }),
        5,
      )
      return { id: connection_id }
    },
    machineRequest: async ([connection, { action, file_id, session_ids = [], lists, grant }]) => {
      const machine = machines.get(connection)
      const files = inbox[machine] ?? []
      if (action === "inbox-list" && file_id) {
        const folder = find(files, file_id)
        const items = folder?.children
        return items ? { result: { items: listed(items), total: items.length, left_out: folder.left_out } } : missing
      }
      if (action === "inbox-list") return { result: { items: listed(files), total: files.length } }
      if (action === "inbox-send") {
        const size = find(files, file_id)?.size
        return size === undefined ? missing : { result: { state: "sent", sent: size, size } }
      }
      if (action === "terminal-details") {
        if (grant !== `grant ${machine}`)
          return { error: "not_found_or_forbidden", message: "This grant is not for this machine." }
        await new Promise((resolve) => setTimeout(resolve, delay))
        if (lists)
          return {
            result: {
              sessions: [],
              lists: lists
                .filter((one) => sends[one.request_id])
                .map(({ request_id }) => ({ request_id, files: sends[request_id] })),
            },
          }
        const shown = terminals[machine] ?? {}
        return {
          result: {
            sessions: session_ids
              .filter((id) => shown[id])
              .map((id) => ({ session_id: id, state: "running", ...shown[id] })),
          },
        }
      }
      if (action !== "inbox-delete") return { error: "invalid_request", message: "The stub does not answer this." }
      if (!find(files, file_id)) return missing
      inbox[machine] = without(files, file_id)
      return { result: {} }
    },
    machineRead: ([connection, { file_id, offset = 0, length }]) => {
      const file = find(inbox[machines.get(connection)] ?? [], file_id)
      if (!file) return missing
      const stored = content[file_id]
      const text = stored && new TextEncoder().encode(stored)
      const size = text ? text.length : file.size
      const data = text ? text.slice(offset, offset + length) : new Uint8Array(Math.min(length, size - offset))
      const name = file.folder ? `${file.name}.zip` : file.name
      return { result: { name, size, etag: '"stub"', offset, length: data.length }, data }
    },
  }
  self.onmessage = ({ data }) => {
    if (data.type !== "call") return
    Promise.resolve(methods[data.method]?.(data.args, data.callbackID)).then((value) =>
      self.postMessage({ type: "result", id: data.id, value }),
    )
  }
}
