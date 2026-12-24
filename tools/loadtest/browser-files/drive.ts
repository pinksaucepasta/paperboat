// Drives browser-files.sh: puts the delay and rate on the line, serves the page and runs it in Chrome.
import { $ } from "bun"
import { join } from "node:path"
// Installed by browser-files.sh outside the repository.
const { chromium } = await import(process.env.PLAYWRIGHT!)

const repo = join(import.meta.dir, "../../..")
const { PAPERBOAT_DRAIN_DIR: dir, PAPERBOAT_FILES_CONTROL: control } = process.env
const edge = Bun.file(join(dir!, "edge.json"))
while (!(await edge.exists())) await Bun.sleep(100)
const { browser_url, h2, h3 } = await edge.json()
while (!(await fetch(`http://${control}/admit`).then((r) => r.status, () => 0))) await Bun.sleep(100)

const built = await Bun.build({ entrypoints: [join(import.meta.dir, "page.ts")], target: "browser", define: { "process.env.NEXT_PUBLIC_TERMINAL_VERSION": '"load"', "process.env.NODE_ENV": '"production"' }, env: "disable" })
if (!built.success) throw new AggregateError(built.logs, "page build failed")
const script = await built.outputs[0].text()
const assets = join(repo, "console/public")
const pages = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  async fetch(request) {
    const { pathname } = new URL(request.url)
    if (pathname === "/") return new Response('<!doctype html><script src="/page.js"></script>', { headers: { "content-type": "text/html" } })
    if (pathname === "/page.js") return new Response(script, { headers: { "content-type": "text/javascript" } })
    const file = Bun.file(join(assets, pathname))
    return (await file.exists()) ? new Response(file) : new Response("", { status: 404 })
  },
})

/** One way of each leg: browser to edge and back, machine to edge and back, delayed and limited apart from each other. */
async function line(delayMs: number, mbit: number) {
  await $`sudo tc qdisc del dev lo root`.quiet().nothrow()
  if (!delayMs) return
  await $`sudo tc qdisc add dev lo root handle 1: prio bands 6 priomap 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0`
  const port = (url: string) => new URL(url.replace(/^\w+:/, "http:")).port
  const legs = [["dport", port(browser_url)], ["sport", port(browser_url)], ["dport", port(h2)], ["sport", port(h2)]]
  for (const [i, [side, p]] of legs.entries()) {
    const band = `1:${i + 2}`
    const shape = mbit ? ["rate", `${mbit}mbit`] : []
    await $`sudo tc qdisc add dev lo parent ${band} handle ${i + 10}: netem limit 200000 delay ${delayMs}ms ${shape}`
    for (const q of i < 2 ? [p] : [p, port(h3)]) await $`sudo tc filter add dev lo parent 1: protocol ip prio 1 u32 match ip ${side} ${q} 0xffff flowid ${band}`
  }
}

const MB = 1_000_000
const label = process.env.LABEL
const chrome = await chromium.launch({ channel: "chrome", args: ["--ignore-certificate-errors"] })
const scenarios: [string, number, number][] = [["same network", 0, 0], ["edge abroad, 300 ms, 100 Mbit/s", 75, 100], ["edge abroad, 300 ms, no rate limit", 75, 0]]
for (const [name, delay, mbit] of scenarios) {
  await line(delay, mbit)
  // The machine's connection was made before the delay. Its streams' windows grow by a round trip yamux measures every
  // 30 s, so without this wait the first files would show a window that a real connection never has.
  if (delay) await Bun.sleep(32_000)
  const page = await (await chrome.newContext({ ignoreHTTPSErrors: true })).newPage()
  page.on("console", (message: { text(): string }) => console.log(`page: ${message.text()}`))
  await page.goto(`http://127.0.0.1:${pages.port}/?control=${control}`)
  const run = async (what: string, size: number) => {
    const result = await page.evaluate(([what, size, limit]: [string, number, number]) => (window as any).pages[what](size, limit), [what, size, 90_000]).catch((error: Error) => ({ failed: error.message.split("\n")[0] }))
    console.log(`RESULT ${JSON.stringify({ label, line: name, what, size: what === "idle" ? undefined : size / MB, ...result })}`)
  }
  await run("idle", 6000)
  for (const size of [5.7 * MB, 50 * MB, 500 * MB]) for (const what of ["upload", "download", ...(label === "new" ? ["pipe"] : [])]) await run(what, size)
  if (mbit && label === "new") {
    // The way from the browser to the edge is gone for 5 seconds, and every connection on it with it.
    const cut = ["INPUT", "-p", "tcp", "--dport", new URL(browser_url.replace("wss:", "https:")).port, "-j", "REJECT", "--reject-with", "tcp-reset"]
    setTimeout(() => $`sudo iptables -I ${cut}`.then(() => undefined), 4000) // a shell command starts when it is awaited
    setTimeout(() => $`sudo iptables -D ${cut}`.then(() => undefined), 9000)
    await run("cut", 50 * MB)
  }
  await page.close()
}
await line(0, 0)
await chrome.close()
await fetch(`http://${control}/done`)
pages.stop(true)
process.exit(0)
