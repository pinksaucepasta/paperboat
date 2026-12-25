// Browser check for "Allow others" on a published service, against a real server: it opens Access with exactly the rule
// for that service on that computer, nothing is saved until the person saves, and a member the rule does not name still
// cannot reach the service. The workspace's policy is put back at the end. Needs a team with two members besides the
// signed-in owner, and two host services of the owner on one of its machines.
//   ORIGIN=<console origin> STATE=<owner's storage state, in the team> CHROME=<Chromium> SERVICE=<name> SECOND=<another host service there> MACHINE=<alias> \
//   NAMED=<email the rule names> OTHER=<email of the other member> OTHER_REACH=<command, exits 0 when OTHER reaches it> \
//   [PW_MODULE=<playwright-core index.mjs>] node check-allow-others.mjs
import { exec } from "node:child_process"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const { ORIGIN, STATE, CHROME, SERVICE, SECOND, MACHINE, NAMED, OTHER, OTHER_REACH } = process.env
for (const [name, value] of Object.entries({
  ORIGIN,
  STATE,
  CHROME,
  SERVICE,
  SECOND,
  MACHINE,
  NAMED,
  OTHER,
  OTHER_REACH,
}))
  if (!value) throw new Error(`${name} is not set; see the header of check-allow-others.mjs`)

const target = `service:${MACHINE}/${SERVICE}`
let failed = 0
const log = (ok, step, detail = "") => {
  if (!ok) failed++
  console.log(
    `${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${String(detail).replace(/\s+/g, " ").slice(0, 300)})` : ""}`,
  )
  return ok
}
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
const reach = () =>
  new Promise((resolve) =>
    exec(OTHER_REACH, { timeout: 40000 }, (error, stdout, stderr) =>
      resolve({ ok: !error, said: `${stdout} ${stderr}`.trim().slice(-200) }),
    ),
  )
/** Every try is refused, for long enough that a new rule would have arrived. */
const refused = async (step, tries = 5) => {
  let last
  for (let i = 0; i < tries; i++) {
    last = await reach()
    if (last.ok) return log(false, step, `reached on try ${i + 1}: ${last.said}`)
    if (i < tries - 1) await sleep(4000)
  }
  return log(true, step, `${tries} tries; ${last.said}`)
}

const browser = await chromium.launch({ executablePath: CHROME })
const page = await (await browser.newContext({ storageState: STATE, viewport: { width: 1440, height: 900 } })).newPage()
page.setDefaultTimeout(30000)
const button = (scope, name) => scope.getByRole("button", { name, exact: true })
const seen = (locator) =>
  locator
    .first()
    .waitFor()
    .then(
      () => true,
      () => false,
    )
const api = (method, path, body) =>
  page.evaluate(
    async ([method, path, body]) => {
      const workspace = document.cookie.match(/(?:^|;\s*)pb-workspace=([a-z0-9-]{1,63})/)[1]
      const response = await fetch(`/api/v1/workspaces/${workspace}/${path}`, {
        method,
        headers: body && { "content-type": "application/json", "idempotency-key": crypto.randomUUID() },
        body: body && JSON.stringify(body),
      })
      return { status: response.status, ...(await response.json()) }
    },
    [method, path, body],
  )
const policy = async () => (await api("GET", "policy")).data
const explain = async (email) =>
  (await api("POST", "policy/explain", { src: `user:${email}`, dst: target, action: "private_access" })).data?.decision
    ?.allowed
// Next keeps the pages visited before mounted but hidden: only the visible editor counts.
const editor = page.locator("textarea[aria-label='Policy file']:visible")
const holds = async (test) => {
  for (let i = 0; i < 60; i++) {
    const text = await editor.inputValue({ timeout: 1000 }).catch(() => undefined)
    if (text !== undefined && test(text)) return text
    await sleep(250)
  }
  return editor.inputValue().catch(() => "")
}
const allowOthers = async (service = SERVICE) => {
  await page.locator("section#services:visible").getByRole("button", { name: service, exact: true }).click()
  await page.locator("[data-slot=sheet-content]:visible").getByRole("button", { name: "Allow others" }).click()
  await page.waitForURL(/\/access\?/)
}
const save = async () => {
  await button(page, "Review changes").click()
  const dialog = page.getByRole("dialog")
  const verb = dialog.getByRole("button", { name: /^Save/ })
  await dialog
    .locator("[data-access-changes]")
    .waitFor()
    .catch(() => {})
  const changes = await dialog.locator("[data-access-changes] li").allInnerTexts()
  await verb.click()
  await dialog.waitFor({ state: "detached" })
  return changes.map((line) => line.replace(/\s+/g, " "))
}

let before
try {
  await page.goto(`${ORIGIN}/?tab=services`)
  before = await policy()
  const saved = JSON.parse(before.policy) // the fixture's policy has no comments
  await refused("before any rule the other member cannot reach it", 2)

  await allowOthers()
  const added = JSON.parse(await holds((text) => text !== before.policy))
  const rule = { src: ["role:member"], dst: [target], allow: ["private_access"] }
  log(
    JSON.stringify(added.rules[0]) === JSON.stringify(rule),
    "Allow others opens Access with the rule for this service on this computer",
    JSON.stringify(added.rules[0]),
  )
  log(
    JSON.stringify({ ...added, rules: added.rules.slice(1) }) ===
      JSON.stringify({ ...saved, rules: saved.rules ?? [] }),
    "and nothing else in the file is changed",
  )
  log(
    await seen(page.getByText("A rule for every member was added")),
    "the page says a rule for every member was added",
  )
  log((await policy()).version === before.version, "nothing is saved yet", `version ${before.version}`)
  await refused("and the other member still cannot reach it", 3)

  const back = async () => {
    await page.locator("a[href='/']:visible").first().click()
    await page.getByRole("tab", { name: /^Services/ }).click()
  }
  await back()
  await allowOthers(SECOND)
  const second = JSON.parse(await holds((text) => text.includes(`/${SECOND}"`)))
  log(
    second.rules[0].dst[0] === `service:${MACHINE}/${SECOND}` && second.rules.length === added.rules.length,
    "Allow others on another service shows that one's rule, not the first one's",
    JSON.stringify(second.rules[0]),
  )
  await button(page, "Discard").click()
  log((await holds((text) => text === before.policy)) === before.policy, "Discard brings back the saved file")
  await back()
  await allowOthers()
  const again = JSON.parse(await holds((text) => text !== before.policy))
  log(JSON.stringify(again) === JSON.stringify(added), "after Discard, Allow others adds the rule again")

  const named = (email) =>
    JSON.stringify(
      { ...added, allow_private_access: true, rules: [{ ...rule, src: [`user:${email}`] }, ...added.rules.slice(1)] },
      null,
      2,
    )
  await editor.fill(named(NAMED))
  await sleep(1500)
  log((await policy()).version === before.version, "editing the rule saves nothing", `version ${before.version}`)
  const gains = await save()
  log(
    gains.length === 1 && gains[0].includes("Gains") && gains[0].includes(NAMED) && gains[0].includes(target.slice(8)),
    "the review names one gain: the member in the rule, this service",
    gains.join("; "),
  )
  const after = await policy()
  log(
    after.version === before.version + 1 && JSON.parse(after.policy).rules[0].src[0] === `user:${NAMED}`,
    "Save stores it as one new version",
    `version ${after.version}`,
  )
  log((await explain(NAMED)) === true, "the server allows the member the rule names")
  log((await explain(OTHER)) === false, "and denies the member it does not name")
  await refused("the member the rule does not name still cannot reach the service")

  // The same command works once the rule names them: the refusals above were the rule's doing.
  await editor.fill(named(OTHER))
  await save()
  let last
  for (let i = 0; i < 20 && !(last = await reach()).ok; i++) await sleep(3000)
  log(last.ok, "once the rule names that member, the same command reaches it", last.said)
} catch (error) {
  log(false, "the check ran to its end", error.message)
  if (process.env.SHOT_DIR) await page.screenshot({ path: `${process.env.SHOT_DIR}/allow-others-failed.png` })
} finally {
  if (before) {
    const now = await policy()
    if (now.policy !== before.policy) {
      const fields = { policy: before.policy, expected_version: now.version }
      let put = await api("PUT", "policy", fields)
      if (put.status === 412) put = await api("PUT", "policy", { ...fields, confirm: put.error?.details?.confirm })
      log((await policy()).policy === before.policy, "the policy is as it was", `status ${put.status}`)
      await sleep(5000)
      await refused("and the other member is out again", 3)
    }
  }
  await browser.close()
}
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
