// The console's browser terminal: open one from a machine, type, read the screen, resize. The renderer keeps its
// rows as DOM text under .terminal-host; the connection state is [data-terminal-phase].
import { check, fail, firstOff, see, textOf, until, where } from "./lib.mjs"
import { main, settled } from "./pages.mjs"

export const phaseOf = (page) => page.locator("[data-terminal-phase]").first().getAttribute("data-terminal-phase", { timeout: 5000 }).catch(() => null)

export async function attached(page, what, timeout = 90000) {
  let phase = null
  const off = firstOff(page, ["connecting", "attached"])
  await until(async () => (phase = await off.note(await phaseOf(page))) === "attached", timeout, `${what}: the terminal is attached`).catch(async (error) => fail(`${error.message}; phase ${phase} at ${where(page)}: ${await textOf(page)}${off.seen()}`))
}

export const screen = (page) => page.evaluate(() => document.querySelector(".terminal-host")?.innerText ?? "").catch(() => "")
// rows are compared without the renderer's non-breaking spaces and trailing blanks
const flat = (text) => text.replace(/ /g, " ").split("\n").map((line) => line.replace(/\s+$/, ""))
export const hasLine = (text, line) => flat(text).some((row) => row.trim() === line)

export async function type(page, command) {
  await page.locator(".terminal-host").first().click()
  await page.keyboard.type(command, { delay: 12 })
  await page.keyboard.press("Enter")
}

export async function sees(page, line, what, timeout = 30000) {
  let last = ""
  await until(async () => hasLine((last = await screen(page)), line), timeout, `${what}: the terminal shows the line "${line}"`, 400).catch((error) => fail(`${error.message}; screen tail: ${flat(last).filter(Boolean).slice(-6).join(" | ").slice(-400)}`))
}

/** The shell's own words per platform (a Windows terminal is cmd.exe). The typed command never contains its output
 * line, so seeing the line means the shell ran it: cmd drops the ^, sh does the sum. */
export function shellWords(windows) {
  return windows
    ? {
        mark: (tag) => ({ command: `echo mk-4^2-${tag}`, line: `mk-42-${tag}` }),
        size: () => `powershell -NoProfile -Command "'size:{0}x{1}:' -f $Host.UI.RawUI.WindowSize.Height, $Host.UI.RawUI.WindowSize.Width"`,
        rows: (tag, count) => `for /L %i in (1,1,${count}) do @echo row-%i-${tag}`,
      }
    : {
        mark: (tag) => ({ command: `echo mk-$((6*7))-${tag}`, line: `mk-42-${tag}` }),
        size: () => `echo "size:$(stty size | tr ' ' x):"`,
        rows: (tag, count) => `i=1; while [ $i -le ${count} ]; do echo "row-$i-${tag}"; i=$((i+1)); done`,
      }
}

export async function live(page, words, tag, what) {
  const marker = words.mark(tag)
  await type(page, marker.command)
  await sees(page, marker.line, what)
  return marker.line
}

/** The size the shell reports now. -> {rows, cols} */
export async function size(page, words, what) {
  const before = flat(await screen(page)).filter((row) => /^size:\d+x\d+:$/.test(row.trim())).length
  await type(page, words.size())
  let found = null
  await until(async () => {
    const rows = flat(await screen(page)).filter((row) => /^size:\d+x\d+:$/.test(row.trim()))
    if (rows.length <= before) return false
    found = /size:(\d+)x(\d+):/.exec(rows[rows.length - 1])
    return Boolean(found)
  }, 30000, `${what}: the shell reports its size`, 400)
  return { rows: Number(found[1]), cols: Number(found[2]) }
}

/** The line is on screen, or reached by scrolling the terminal back with the wheel. Ends scrolled to the bottom again. */
export async function scrollsBackTo(page, line, what) {
  const host = page.locator(".terminal-host").first()
  await host.hover()
  let found = hasLine(await screen(page), line)
  for (let i = 0; i < 80 && !found; i++) {
    await page.mouse.wheel(0, -1200)
    await page.waitForTimeout(150)
    found = hasLine(await screen(page), line)
  }
  check(found, `${what}: scrolling back does not reach the line "${line}"`)
  for (let i = 0; i < 20; i++) await page.mouse.wheel(0, 4000)
}

/** Machine page -> Terminals tab -> New terminal (it opens its own tab). -> {page, path} */
export async function openNewTerminal(h, context, from, machineId, what) {
  await from.goto(`${h.origin}/machines/${machineId}/terminals`, { waitUntil: "domcontentloaded" })
  await settled(from, `${what}: the machine's Terminals tab`)
  const button = main(from).getByRole("button", { name: "New terminal" }).first()
  await see(from, button, `${what}: the New terminal button`)
  await until(() => button.isEnabled(), 60000, `${what}: New terminal is enabled (the machine is online)`)
  const popup = context.waitForEvent("page", { timeout: 30000 })
  await button.click()
  const page = await popup.catch(() => fail(`${what}: New terminal opened no tab`))
  await page.waitForURL(/\/terminals\/(?!new)[^/?]+/, { timeout: 90000 }).catch(async () => fail(`${what}: no terminal session opened at ${where(page)}: ${await textOf(page)}`))
  await attached(page, what)
  return { page, path: new URL(page.url()).pathname }
}
