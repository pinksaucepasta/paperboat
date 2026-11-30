// G-10 first part: New terminal on the machine, echo, resize, scrollback, reload the tab (reattach with history),
// a second tab on the same session. The session is left running. args {machineId, windows, tag}.
import { check, drive, fail } from "./lib.mjs"
import { attached, live, openNewTerminal, screen, scrollsBackTo, sees, shellWords, size, type } from "./terminal.mjs"

await drive(async (h) => {
  const { machineId, windows, tag } = h.args
  const words = shellWords(windows)
  const home = await h.page()
  const engine = h.engine

  h.step(`${engine}: open a new terminal from the machine page`)
  const { page, path } = await openNewTerminal(h, h.main, home, machineId, engine)

  h.step(`${engine}: echo runs`)
  const first = await live(page, words, `${tag}a`, `${engine} echo`)

  h.step(`${engine}: resize reaches the shell`)
  const wide = await size(page, words, `${engine} before resize`)
  await page.setViewportSize({ width: 760, height: 520 })
  await page.waitForTimeout(1500)
  let narrow = wide
  for (let i = 0; i < 6 && !(narrow.cols < wide.cols && narrow.rows < wide.rows); i++) {
    narrow = await size(page, words, `${engine} after resize`)
    if (!(narrow.cols < wide.cols && narrow.rows < wide.rows)) await page.waitForTimeout(2000)
  }
  check(narrow.cols < wide.cols && narrow.rows < wide.rows, `${engine}: after shrinking the window the shell still reports ${narrow.rows}x${narrow.cols} (before ${wide.rows}x${wide.cols})`)
  await page.setViewportSize({ width: 1280, height: 800 })

  h.step(`${engine}: scrollback`)
  await type(page, words.rows(tag, 150))
  await sees(page, `row-150-${tag}`, `${engine} 150 rows`)
  await scrollsBackTo(page, `row-1-${tag}`, `${engine} scrollback`)

  h.step(`${engine}: reload reattaches with history`)
  await page.reload({ waitUntil: "domcontentloaded" })
  await attached(page, `${engine} after reload`)
  await sees(page, `row-150-${tag}`, `${engine} history after reload`, 45000)
  await scrollsBackTo(page, first, `${engine} history after reload`)
  await live(page, words, `${tag}b`, `${engine} live after reload`)

  h.step(`${engine}: a second tab joins the same session`)
  const second = await h.main.newPage()
  await second.goto(h.origin + path, { waitUntil: "domcontentloaded" })
  await attached(second, `${engine} second tab`)
  await sees(second, `mk-42-${tag}b`, `${engine} second tab shows the history`, 45000)
  const fromSecond = words.mark(`${tag}c`)
  await type(second, fromSecond.command)
  await sees(second, fromSecond.line, `${engine} typing in the second tab`)
  await sees(page, fromSecond.line, `${engine} the first tab sees what the second typed`)
  await live(page, words, `${tag}d`, `${engine} the first tab still types`)
  await sees(second, `mk-42-${tag}d`, `${engine} the second tab sees what the first typed`)
  if (!(await screen(page)).includes(`mk-42-${tag}d`)) fail(`${engine}: the first tab lost the session`)

  h.noServerErrors(`${engine} terminal`)
  return { path, last: `mk-42-${tag}d` }
})
