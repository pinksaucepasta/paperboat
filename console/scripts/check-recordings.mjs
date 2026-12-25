// Teams session recordings in the console: the key, list, replay and the terminal's REC control.
//   STATE=<storage state of a team owner> CHROME=<Chromium> CONSOLE_ORIGIN=<console origin> TEAM=<team workspace id> [PW_MODULE]
//   [MACHINE=<team machine id, online, with a recording key set up>]  terminal rows: start, REC, stop
//   [RECORDING=<recording id> VAULT_PASSWORD_FILE=<file holding the owner's vault password>]  replay rows
//   [TINY_RECORDING=<id of a recording under a second long> VAULT_PASSWORD_FILE]  a few keystrokes still replay with a length
//   [OFFLINE_RECORDING=<recording id on an offline machine>]  the offline state
//   [LONG_RECORDING=<id of a recording of tens of MB> VAULT_PASSWORD_FILE]  removing replay permission closes an open replay.
//     DESTRUCTIVE: removing the team's only replay rule deletes the owner's sealed copy of the recording key (by design), and
//     adding the rule back does not restore it. Run it last, on a team whose recording key you can set up again.
//   node check-recordings.mjs
// Rows without their variables are skipped and say so. Nothing secret is printed: no password, ticket or terminal text.
import { readFileSync } from "node:fs"

// ESM ignores NODE_PATH: PW_MODULE is the path of playwright-core's index.mjs when it is not installed next to this file.
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")

const { STATE, CHROME, CONSOLE_ORIGIN: origin, TEAM: team, MACHINE: machine, RECORDING: recording } = process.env
for (const [name, value] of Object.entries({ STATE, CHROME, CONSOLE_ORIGIN: origin, TEAM: team }))
  if (!value) throw new Error(`${name} is not set; see the header of check-recordings.mjs`)

const browser = await chromium.launch({ executablePath: CHROME })
const ctx = await browser.newContext({ storageState: STATE, viewport: { width: 1280, height: 900 } })
let failed = 0
const log = (ok, step, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${detail})` : ""}`)
}
const skip = (step, why) => console.log(`SKIP  ${step}  (${why})`)
const get = async (path) => {
  const res = await ctx.request.get(`${origin}/api/v1/${path}`)
  return { status: res.status(), body: await res.json().catch(() => null) }
}
const workspace = (id) => ctx.addCookies([{ name: "pb-workspace", value: id, url: origin }])
const page = await ctx.newPage()

try {
  // 1. Personal: recordings are on every plan (the key setup card, or the list), never the Teams upgrade state.
  await workspace("personal")
  await page.goto(`${origin}/terminals?view=recordings`, { waitUntil: "networkidle", timeout: 120000 })
  const personalReady = await page
    .locator("[data-recording-setup], [data-recordings], [data-recordings-empty]")
    .first()
    .waitFor({ timeout: 20000 })
    .then(
      () => true,
      () => false,
    )
  log(
    personalReady && !(await page.locator("[data-recordings-upgrade]").count()),
    "Personal shows recordings (setup or list), not the Teams upgrade state",
  )

  // 2. The team's list matches the server's first page.
  await workspace(team)
  const list = await get(`teams/${encodeURIComponent(team)}/recordings?limit=50&offset=0`)
  await page.goto(`${origin}/terminals?view=recordings`, { waitUntil: "networkidle", timeout: 120000 })
  if (list.status === 409)
    log(await page.locator("[data-recordings-upgrade]").isVisible(), "a team without the plan shows the upgrade state")
  else {
    const rows = list.body?.data?.recordings ?? []
    if (rows.length === 0)
      log(
        await page
          .getByText("No recordings yet")
          .waitFor({ timeout: 20000 })
          .then(
            () => true,
            () => false,
          ),
        "an empty team shows No recordings yet",
      )
    else {
      await page.locator("[data-recording-id]").first().waitFor({ timeout: 30000 })
      const shown = await page
        .locator("[data-recording-id]")
        .evaluateAll((els) => els.map((el) => el.getAttribute("data-recording-id")))
      log(
        JSON.stringify(shown) === JSON.stringify(rows.map((r) => r.id)),
        "the list shows the server's first page in order",
        `${rows.length} of ${list.body.data.total}`,
      )
      const pager = await page
        .locator("[data-list-range]")
        .textContent()
        .catch(() => null)
      log(
        list.body.data.total > 50 ? pager?.includes(`of ${list.body.data.total}`) : pager === null,
        "the pager follows the server total",
        pager ?? "one page",
      )
      const first = rows[0]
      await page.goto(`${origin}/machines/${encodeURIComponent(first.machine_id)}/recordings`, {
        waitUntil: "networkidle",
        timeout: 120000,
      })
      const own = await get(
        `teams/${encodeURIComponent(team)}/recordings?limit=50&offset=0&machine=${encodeURIComponent(first.machine_id)}`,
      )
      await page
        .locator("[data-recording-id]")
        .first()
        .waitFor({ timeout: 30000 })
        .catch(() => {})
      const tab = await page
        .locator("[data-recording-id]")
        .evaluateAll((els) => els.map((el) => el.getAttribute("data-recording-id")))
      log(
        JSON.stringify(tab) === JSON.stringify((own.body?.data?.recordings ?? []).map((r) => r.id)),
        "a machine's tab lists only its recordings",
        first.machine_name,
      )
    }
  }

  // 3. The list shows the key only when it needs a person: the "…" menu replaces it, and a key nobody holds is reset.
  const key = await get(`teams/${encodeURIComponent(team)}/recording-key`)
  await page.goto(`${origin}/terminals?view=recordings`, { waitUntil: "networkidle", timeout: 120000 })
  if (key.status === 409) skip("recording key actions", "the team has no Teams plan")
  else {
    const state = key.body.data
    const held = state.viewers.some((viewer) => viewer.has_grant)
    log(
      (await page.locator("[data-recording-key-lost]").count()) === (state.key?.reset_public_key && !held ? 1 : 0),
      "a key nobody holds offers a reset, and only then",
    )
    const menu = page.getByRole("button", { name: "Recording key actions" })
    const mine = state.key && state.my_key?.generation === state.key.generation
    if (mine && (await page.locator("[data-recordings]").count())) {
      await menu.click()
      log(
        await page
          .locator("[data-recording-key-replace]")
          .waitFor({ timeout: 5000 })
          .then(
            () => true,
            () => false,
          ),
        "the menu offers Replace key",
      )
      await page.keyboard.press("Escape")
    } else log((await menu.count()) === 0, "no key menu without your own copy of the key")
  }

  // 4. Replay: unlock, load, play/pause, seek, speed; then the error states.
  if (recording && process.env.VAULT_PASSWORD_FILE) {
    await page.goto(`${origin}/recordings/${encodeURIComponent(recording)}`, {
      waitUntil: "networkidle",
      timeout: 120000,
    })
    log(
      (await page.locator("main[data-recording-phase]").getAttribute("data-recording-phase")) === "locked",
      "a locked vault asks to unlock first",
    )
    await page
      .getByLabel("Environment password")
      .filter({ visible: true })
      .fill(readFileSync(process.env.VAULT_PASSWORD_FILE, "utf8").trim())
    await page.getByRole("button", { name: "Unlock" }).click()
    const ready = await page
      .locator("main[data-recording-phase=ready]")
      .waitFor({ timeout: 120000 })
      .then(
        () => true,
        () => false,
      )
    log(
      ready,
      "the recording loads and decrypts",
      ready
        ? ""
        : await page
            .locator("[data-recording-error]")
            .first()
            .getAttribute("data-recording-error", { timeout: 2000 })
            .catch(() => ""),
    )
    if (ready) {
      const clock = () => page.locator("[data-recording-time]").textContent()
      const until = async (probe, ms = 6000) => {
        for (let waited = 0; waited < ms; waited += 250) {
          if (await probe()) return true
          await page.waitForTimeout(250)
        }
        return false
      }
      const t0 = await clock()
      log(await until(async () => (await clock()) !== t0), "it plays on its own", `${t0} -> ${await clock()}`)
      await page.locator("[data-recording-toggle]").click()
      const paused = await clock()
      await page.waitForTimeout(1500)
      log(
        (await clock()) === paused &&
          (await page.locator("[data-recording-toggle]").getAttribute("data-recording-toggle")) === "play",
        "pause stops the clock",
        paused,
      )
      log(
        await until(async () => (await page.locator(".terminal-host").innerHTML()).length > 0),
        "the terminal renderer shows the recording",
      )
      await page.getByRole("button", { name: "4×" }).click()
      log(
        (await page.getByRole("button", { name: "4×" }).getAttribute("aria-pressed")) === "true",
        "speed 4× is selected",
      )
      // A keyboard seek to the start (an empty screen is right there: the first output comes after it).
      await page.getByLabel("Position").press("Home")
      log(
        await until(async () => (await clock())?.startsWith("0:00")),
        "the seek bar moves to the start",
        await clock(),
      )
    }
    // A recording of a few keystrokes lasts under a second: it still has a length, plays out and ends at its end.
    if (process.env.TINY_RECORDING) {
      await page.goto(`${origin}/recordings/${encodeURIComponent(process.env.TINY_RECORDING)}`, {
        waitUntil: "networkidle",
        timeout: 120000,
      })
      await page
        .getByLabel("Environment password")
        .filter({ visible: true })
        .fill(readFileSync(process.env.VAULT_PASSWORD_FILE, "utf8").trim())
      await page.getByRole("button", { name: "Unlock" }).click()
      const tinyReady = await page
        .locator("main[data-recording-phase=ready]")
        .waitFor({ timeout: 120000 })
        .then(
          () => true,
          () => false,
        )
      log(tinyReady, "a very short recording loads and decrypts")
      if (tinyReady) {
        let label = ""
        for (let waited = 0; waited < 8000; waited += 250) {
          label = (await page.locator("[data-recording-time]").textContent()) ?? ""
          const [position, total] = label.split(" / ")
          if (total && total !== "0:00" && position === total) break
          await page.waitForTimeout(250)
        }
        const [position, total] = label.split(" / ")
        log(
          Boolean(total) && total !== "0:00" && position === total,
          "a very short recording has a length and plays to its end",
          label,
        )
        log((await page.locator(".terminal-host").innerHTML()).length > 0, "a very short recording shows its output")
      }
    }
    // A full navigation locks the vault again: unlock before the error states, which sit behind it.
    const unlock = async () => {
      if ((await page.locator("main[data-recording-phase]").getAttribute("data-recording-phase")) !== "locked") return
      await page
        .getByLabel("Environment password")
        .filter({ visible: true })
        .fill(readFileSync(process.env.VAULT_PASSWORD_FILE, "utf8").trim())
      await page.getByRole("button", { name: "Unlock" }).click()
    }
    await page.goto(`${origin}/recordings/rec_00000000-0000-4000-8000-000000000000`, {
      waitUntil: "networkidle",
      timeout: 120000,
    })
    await unlock()
    log(
      await page
        .locator("[data-recording-error=recording_not_found]")
        .waitFor({ timeout: 30000 })
        .then(
          () => true,
          () => false,
        ),
      "an unknown recording says it doesn't exist",
    )
    if (process.env.OFFLINE_RECORDING) {
      await page.goto(`${origin}/recordings/${encodeURIComponent(process.env.OFFLINE_RECORDING)}`, {
        waitUntil: "networkidle",
        timeout: 120000,
      })
      await unlock()
      log(
        await page
          .locator("[data-recording-error=machine_unavailable]")
          .waitFor({ timeout: 60000 })
          .then(
            () => true,
            () => false,
          ),
        "an offline machine says so and offers Retry",
      )
    } else skip("offline machine state", "OFFLINE_RECORDING not set")
  } else skip("replay rows", "RECORDING and VAULT_PASSWORD_FILE not set")

  // 5. Terminal: the owner starts recording, REC shows, the server lists it, stop clears REC.
  if (machine) {
    await page.goto(
      `${origin}/terminals/new?machine=${encodeURIComponent(machine)}&workspace=${encodeURIComponent(team)}`,
      { timeout: 120000 },
    )
    await page.waitForURL(/\/terminals\/(?!new)[^/?]+/, { timeout: 90000 })
    const session = page.url().match(/\/terminals\/([^/?]+)/)?.[1]
    const attached = await page
      .locator("[data-terminal-phase=attached]")
      .waitFor({ timeout: 90000 })
      .then(
        () => true,
        () => false,
      )
    log(attached, "the terminal attaches", session)
    await page.getByRole("button", { name: "Start recording" }).click()
    log(
      await page
        .locator("[data-terminal-recording]")
        .waitFor({ timeout: 15000 })
        .then(
          () => true,
          () => false,
        ),
      "Start recording shows REC",
    )
    // Typing right after the click goes to the shell: a button that kept focus would stop and restart the recording on Space and Enter.
    await page.keyboard.type("echo recfocus", { delay: 10 })
    await page.keyboard.press("Enter")
    await page.waitForTimeout(1500)
    log(
      (await page.locator("[data-terminal-recording]").count()) > 0,
      "typing after Start recording does not toggle it",
    )
    let live
    for (let i = 0; i < 20 && !live; i++) {
      await page.waitForTimeout(1000)
      live = (
        await get(`teams/${encodeURIComponent(team)}/recordings?session=${session}`)
      ).body?.data?.recordings?.find((r) => r.state === "recording")
    }
    log(Boolean(live), "the server lists the live recording", live?.id ?? "")
    await page.getByRole("button", { name: "Stop recording" }).click()
    log(
      await page
        .locator("[data-terminal-recording]")
        .waitFor({ state: "detached", timeout: 15000 })
        .then(
          () => true,
          () => false,
        ),
      "Stop recording clears REC",
    )
    if (session) await ctx.request.delete(`${origin}/api/v1/terminal-sessions/${session}`).catch(() => {})
  } else skip("terminal rows", "MACHINE not set")

  // 6. Removing the viewer's replay permission closes a replay that is still downloading (F25-05). The team's replay
  // rules become terminal rules in the policy file while the replay streams, then the file is put back.
  if (process.env.LONG_RECORDING && process.env.VAULT_PASSWORD_FILE) {
    const editor = await ctx.newPage()
    await editor.goto(`${origin}/access`, { waitUntil: "networkidle", timeout: 120000 })
    const file = editor.getByLabel("Policy file")
    await file.waitFor({ timeout: 30000 })
    const original = await file.inputValue()
    const save = async (text) => {
      await file.fill(text)
      await editor.getByRole("button", { name: "Review changes" }).click()
      await editor.getByRole("dialog").getByRole("button", { name: /^Save/ }).click({ timeout: 30000 })
      await editor.getByRole("dialog").waitFor({ state: "detached", timeout: 30000 })
    }
    const viewer = await ctx.newPage()
    await viewer.goto(`${origin}/recordings/${encodeURIComponent(process.env.LONG_RECORDING)}`, {
      waitUntil: "networkidle",
      timeout: 120000,
    })
    await viewer
      .getByLabel("Environment password")
      .filter({ visible: true })
      .fill(readFileSync(process.env.VAULT_PASSWORD_FILE, "utf8").trim())
    await viewer.getByRole("button", { name: "Unlock" }).click()
    const downloading = await viewer
      .locator("[data-recording-loading]")
      .waitFor({ timeout: 60000 })
      .then(
        () => true,
        () => false,
      )
    log(downloading, "the long recording is downloading")
    try {
      await save(original.replaceAll('"recording_view"', '"terminal"'))
      const t0 = Date.now()
      const outcome = await viewer
        .locator("main[data-recording-phase]")
        .evaluate(async (main) => {
          for (let i = 0; i < 240; i++) {
            const phase = main.getAttribute("data-recording-phase")
            if (phase === "failed" || phase === "ready") return phase
            await new Promise((r) => setTimeout(r, 500))
          }
          return "loading"
        })
        .catch(() => "unknown")
      if (outcome === "ready")
        skip(
          "permission removal closes the replay",
          "the whole recording had downloaded before the rule was removed; use a longer recording",
        )
      else
        log(
          outcome === "failed",
          "removing replay permission ends the open replay",
          `${outcome} after ${Math.round((Date.now() - t0) / 1000)} s`,
        )
    } finally {
      await save(original)
      log((await file.inputValue()) === original, "the policy file is back")
    }
    await viewer.close()
    await editor.close()
  } else skip("permission removal closes the replay", "LONG_RECORDING and VAULT_PASSWORD_FILE not set")
} finally {
  await browser.close()
}
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
