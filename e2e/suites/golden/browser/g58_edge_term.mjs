// G-58: an open console terminal while the edge it goes through restarts. The controller (g58_edge_restart_terminal.py)
// restarts the edge; it and this driver talk through files in h.out: edge.json -> go -> printing -> restarted | abort.
// The driver measures; the controller judges. Asserts only the agreed hooks (data-terminal-gaps and
// .terminal-host paperboatTerminalText()), never innerText, so it fails until the console has them.
// Counters and dead-end reading follow L7's rig (lanes/l7-rig/l7_edge_restart_terminal.mjs). args {machineId, tag, lines, skip}.
import { existsSync, readFileSync } from "node:fs"
import { drive, fail, until, writePrivate } from "./lib.mjs"
import { hasLine, live, openNewTerminal, phaseOf, screen, sees, shellWords, type } from "./terminal.mjs"

const COUNTERS = ["reconnects", "replays", "resyncs", "gaps", "close"]
const counters = (page) =>
  page.evaluate((names) => Object.fromEntries(names.map((name) => [name, document.querySelector("[data-terminal-phase]")?.getAttribute(`data-terminal-${name}`) ?? null])), COUNTERS).catch(() => ({}))

await drive(async (h) => {
  const { machineId, tag, lines, skip } = h.args
  const words = shellWords(false)
  const home = await h.page()
  const tickets = [] // the edge each browser ticket named, in order; never the ticket itself
  h.main.on("response", async (response) => {
    if (!new URL(response.url()).pathname.endsWith("/browser-ticket") || !response.ok()) return
    const data = await response.json().then((body) => body?.data ?? body).catch(() => null)
    if (data?.edge_node_id) tickets.push({ edge: data.edge_node_id, host: URL.canParse(data.stream_url) ? new URL(data.stream_url).host : "", at: new Date().toISOString() })
  })
  const phases = new Set()
  const watch = async (page) => {
    const phase = await phaseOf(page)
    if (phase) phases.add(phase)
    return phase
  }
  // the controller's answer: the first of names whose file exists; the phase is sampled meanwhile
  const answer = async (page, names, timeout, what) => {
    const said = await until(async () => (await watch(page), names.find((name) => existsSync(`${h.out}/${name}`))), timeout, what)
    if (said === "abort") fail(`the controller stopped the row: ${readFileSync(`${h.out}/abort`, "utf8")}`)
  }

  h.step("open a new terminal; its ticket names the edge")
  const { page } = await openNewTerminal(h, h.main, home, machineId, "edge restart")
  await live(page, words, `${tag}a`, "echo before the restart")
  if (!tickets.length) fail("no browser ticket of this terminal named an edge: the session's edge is unknown")
  const before = await counters(page)
  writePrivate(`${h.out}/edge.json`, JSON.stringify(tickets[0]))
  await answer(page, ["go", "abort"], 300000, "the controller found the session's edge")

  h.step("print the numbered lines; the controller restarts the edge")
  const echo = skip ? `[ $i -eq ${skip} ] || echo "edgeseq-${tag}-$i"` : `echo "edgeseq-${tag}-$i"`
  const done = `edgeseq-done-42-${tag}`
  await type(page, `for i in $(seq 1 ${lines}); do ${echo}; sleep 0.5; done; echo "edgeseq-done-$((6*7))-${tag}"`)
  await sees(page, `edgeseq-${tag}-3`, "the printer runs")
  writePrivate(`${h.out}/printing`, new Date().toISOString())
  await answer(page, ["restarted", "abort"], 600000, "the controller restarted the edge")

  h.step("the same page attaches again and the printer finishes")
  await until(async () => (await watch(page)) === "attached", 120000, "the terminal is attached again after the edge restart")
  await until(async () => (await watch(page), hasLine(await screen(page), done)), (lines * 0.5 + 180) * 1000, `the printer's last line ${done}`, 1000)

  h.step("typing after the reconnect echoes; read the terminal")
  const after = await counters(page)
  let typed = ""
  await live(page, words, `${tag}b`, "echo after the edge restart").catch((error) => (typed = error.message))
  const text = await page.locator(".terminal-host").first().evaluate((el) => (typeof el.paperboatTerminalText === "function" ? el.paperboatTerminalText() : null))
  const row = new RegExp(`^edgeseq-${tag}-(\\d+)$`)
  const numbers = typeof text === "string" ? text.split("\n").map((line) => row.exec(line.trim())).filter(Boolean).map((match) => Number(match[1])) : null
  return { tickets, before, after, phase: await watch(page), phases: [...phases], numbers, echo: typed, serverErrors: h.serverErrors.slice(0, 10) }
})
