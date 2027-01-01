// The version this worker was asked for with, for the files it loads too: browsers keep them for good (next.config.ts).
const version = self.location.search
let TerminalOutputFlow
const flows = new Map()
const connections = new Map()
let ended = false
function fatal(reason) {
  if (ended) return
  ended = true
  for (const flow of flows.values()) flow.close()
  flows.clear()
  connections.clear()
  self.postMessage({ type: "fatal", reason: String(reason ?? "") })
  self.close()
}

async function start() {
  const [flow, , response] = await Promise.all([
    import(`./output-flow.js${version}`),
    import(`./wasm_exec.js${version}`),
    fetch(`./browserterminal.wasm${version}`),
  ])
  TerminalOutputFlow = flow.TerminalOutputFlow
  const go = new globalThis.Go()
  if (!response.ok) throw new Error("runtime unavailable")
  const { instance } = await WebAssembly.instantiate(await response.arrayBuffer(), go.importObject)
  void go.run(instance).then(() => fatal("runtime exited"), (error) => fatal(`runtime failed: ${error}`))
  for (let attempt = 0; attempt < 200; attempt++) {
    if (globalThis.paperboatBrowserTerminal) return globalThis.paperboatBrowserTerminal
    await new Promise((resolve) => setTimeout(resolve, 10))
  }
  throw new Error("runtime unavailable")
}
const ready = start()
void ready.catch((error) => fatal(`start failed: ${error}`))

/** A file the page is still receiving, read the way Go reads a File: one slice at a time. */
const portFile = ({ size, port }) => ({
  size,
  slice: (from) => ({
    arrayBuffer: () =>
      new Promise((resolve) => {
        port.onmessage = ({ data }) => resolve(data)
        port.postMessage(from)
      }),
  }),
})

function leave(id, callbackID) {
  const key = callbackID ?? connections.get(id)
  if (key !== undefined) {
    flows.get(key)?.close()
    flows.delete(key)
  }
  connections.delete(id)
  globalThis.paperboatBrowserTerminal?.leave(id)
}

self.onmessage = async ({ data }) => {
  if (ended) return
  if (data.type === "consumed") { flows.get(data.callbackID)?.consumed(data.id); return }
  if (data.type === "leave") { leave(data.id, data.callbackID); return }
  if (data.type !== "call") return
  try {
    const api = await ready
    if (ended) return
    let value
    if (data.method === "ready") value = null
    else if (data.method === "connect") {
      if (flows.size >= 64) throw new Error("connection limit")
      const callbackID = data.callbackID
      let connectionID = ""
      const flow = new TerminalOutputFlow({
        send: (batch) => {
          const buffers = []
          for (const event of batch.events) {
            if (event.data) buffers.push(event.data.buffer)
            if (event.screen) buffers.push(event.screen.buffer)
          }
          self.postMessage({ type: "events", callbackID, batch }, [...new Set(buffers)])
        },
        // Leave outside the Go output callback: the flow drops output from inside it.
        resync: () => setTimeout(() => connectionID && api.resync(connectionID), 0),
        overflow: () => {
          // A fresh authenticated checkpoint recovers a persistently slow
          // consumer. Never skip arbitrary VT bytes to pretend it caught up.
          self.postMessage({ type: "events", callbackID, batch: { id: -1, events: [{ type: "state", connection_id: connectionID, state: "reconnecting", code: "output_backpressure" }] } })
          // Leave outside the Go output callback; cleanup can invoke Go again.
          setTimeout(() => leave(connectionID, callbackID), 0)
        },
      })
      flows.set(callbackID, flow)
      value = api.connect(...data.args, (event) => {
        connectionID ||= event.connection_id
        flow.push(event)
      })
      if (value.id) {
        connectionID = value.id
        connections.set(connectionID, callbackID)
      } else {
        flow.close()
        flows.delete(callbackID)
      }
    } else if (["createIdentity", "inspectRoot", "discardIdentity", "sendInput", "resize", "activity", "visible", "resync", "probe", "ack", "cursor", "hashFile", "packFolder", "fileRequest", "uploadFile", "inspectorRequest", "recordingControl", "recordingRead", "history", "machineRequest", "machineRead"].includes(data.method)) {
      if (data.method === "uploadFile" && !(data.args[2] instanceof Blob)) data.args[2] = portFile(data.args[2])
      value = await api[data.method](...data.args)
    } else throw new Error("invalid method")
    // A file range moves to the page instead of being copied.
    self.postMessage({ type: "result", id: data.id, value }, value?.data instanceof Uint8Array ? [value.data.buffer] : [])
  } catch {
    self.postMessage({ type: "result", id: data.id, error: true })
  }
}
