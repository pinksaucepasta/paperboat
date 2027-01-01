import { expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { join } from "node:path"

// The page calls its terminal through a worker by method name, and the worker calls the WebAssembly module by the same
// name. An unknown name is only a rejected promise, which callers swallow, so the three lists are compared here.
const read = (path: string) => readFileSync(join(import.meta.dir, path), "utf8")
const names = (text: string, pattern: RegExp) => [...text.matchAll(pattern)].map((m) => m[1]).sort()

const page = read("browser-terminal-wasm.ts")
const worker = read("../../public/terminal/browser-terminal-worker.js")
const wasm = names(read("../../../cli/internal/browserterminal/page_js.go"), /api\.Set\("(\w+)"/g)
const calls = names(page, /\bcall\("(\w+)"/g)
const messages = names(page, /postMessage\(\{ type: "(\w+)"/g).filter((t) => t !== "call")

const allowed = worker.match(/\[([^\]]*)\]\.includes\(data\.method\)/)?.[1] ?? ""
const special = names(worker, /data\.method === "(\w+)"/g)
const accepted = new Set([...names(allowed, /"(\w+)"/g), ...special])
const handled = names(worker, /data\.type [!=]== "(\w+)"/g)

test("the worker accepts every method the page calls", () => {
  expect(calls.length).toBeGreaterThan(15)
  // "visible" is the one known gap; delete it here when the worker's list gains it.
  expect(calls.filter((name) => !accepted.has(name))).toEqual(["visible"])
  expect(messages.filter((type) => !handled.includes(type))).toEqual([])
})

test("the WebAssembly module answers every method the worker passes on", () => {
  // "ready" is the worker's own handshake.
  expect(
    [...accepted, ...calls, ...messages.filter((t) => t !== "consumed")].filter(
      (n) => n !== "ready" && !wasm.includes(n),
    ),
  ).toEqual([])
})
