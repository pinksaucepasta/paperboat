// Browser check: a recording is shared from its row (who can open it, when it ends, the link, stopping), the list says so,
// and the link's page plays it for someone who is not signed in, whose secret reaches no server. Runs against
// scripts/pages-stub.mjs with stand-ins for the vault and terminal workers (their Go code has its own tests):
//   ORIGIN=http://127.0.0.1:3171 PW_MODULE=... PW_CHROMIUM=... node scripts/check-recording-share.mjs [shots dir]
import { mkdirSync } from "node:fs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const shots = process.argv[2]
if (shots) mkdirSync(shots, { recursive: true })
let failed = 0
const pass = (name, ok, note = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"} ${name}${note ? ` — ${note}` : ""}`)
}
const secret = "Zm9yLXRoZS1zaGFyZS1jaGVjay1vbmx5LW5vdC1hLWtleQ".slice(0, 43)

/** Runs in the page: answers the two workers. */
function workers(secret) {
  const Real = window.Worker
  const line = (time, data) => JSON.stringify([time, "o", data])
  const prompt = "\x1b[32mana@homelab\x1b[0m:\x1b[34m~/app\x1b[0m$ "
  const cast = [
    JSON.stringify({ version: 2, width: 100, height: 30, timestamp: 1766480000 }),
    line(0.1, prompt),
    line(0.4, "./deploy.sh production\r\n"),
    line(0.6, "Building 42 files\r\n\x1b[32mBuild finished in 3.1s\x1b[0m\r\n"),
    line(
      0.8,
      "Uploading to homelab  ########################  100%\r\nRestarting web.service\r\n\x1b[32mDeployed.\x1b[0m\r\n" +
        prompt,
    ),
    line(95, ""),
  ].join("\n")
  const sealed = "c2VhbGVk"
  const names = ["nightly deploy", "", "fix nginx on homelab"]
  const vault = (request) =>
    ({
      "recording-names-open": () => ({
        name: request.name_sealed ? names[Number(request.recording_id.slice(4)) % 3] : "",
        command: ["vim /etc/nginx/nginx.conf", "docker compose up -d", "journalctl -fu web"][
          Number(request.recording_id.slice(4)) % 3
        ],
      }),
      "recording-share-create": () => ({ secret, secret_sealed: sealed, key_sealed: sealed, name_sealed: sealed }),
      "recording-share-secret": () => ({ secret }),
      "recording-share-open": () => (request.secret === secret ? { handle: "h", name: "nightly deploy" } : undefined),
      "recording-segment": () => ({ text: cast, final: true }),
    })[request.action]?.() ?? {}
  const terminal = {
    createIdentity: { id: "i", public_key_sha256: "pk" },
  }
  window.Worker = function (url, options) {
    const kind = String(url).startsWith("/environment-vault/")
      ? "vault"
      : String(url).startsWith("/terminal/")
        ? "terminal"
        : undefined
    if (!kind) return new Real(url, options)
    const worker = {
      terminate() {},
      postMessage(message) {
        const data =
          kind === "vault"
            ? { id: message.id, reply: JSON.stringify({ data: vault(JSON.parse(message.request)) }) }
            : { type: "result", id: message.id, value: terminal[message.method] }
        setTimeout(() => worker.onmessage?.({ data }), 5)
      },
    }
    return worker
  }
}

const vault = { issuer: origin, account_id: "acc_0", generation: 1, document_id: "sha256:0", envelope: "c2VhbGVk" }
const views = [
  { name: "desktop", viewport: { width: 1440, height: 900 } },
  { name: "phone", viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true },
]
const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })

async function open(device, cookies) {
  const context = await browser.newContext({ ...device, reducedMotion: "reduce" })
  await context.addInitScript(workers, secret)
  if (cookies)
    await context.addCookies([
      { name: "pb-dev-session", value: "rows", url: origin },
      { name: "pb-workspace", value: "personal", url: origin },
    ])
  await context.route("**/api/v1/environment-vault?**", (route) =>
    route.fulfill({ json: { data: { issuer: origin, vault } } }),
  )
  await context.route("https://bucket.example.test/**", (route) =>
    route.fulfill({ body: "segment", headers: { "access-control-allow-origin": "*" } }),
  )
  const requests = []
  context.on("request", (request) => requests.push(request))
  const page = await context.newPage()
  page.setDefaultTimeout(15_000)
  page.on("pageerror", (error) => pass("no page error", false, error.message.slice(0, 200)))
  return { context, page, requests }
}

const unlock = async (within) => {
  await within.getByLabel("Environment password").fill("password")
  await within.getByRole("button", { name: "Unlock" }).click()
}

/** Sharing from the console: the list, the dialog and what the server is asked. */
async function sharing(device, colorScheme, at) {
  const console_ = await open({ ...device, colorScheme }, true)
  const page = console_.page
  const shot = (name, of = page) => shots && of.screenshot({ path: `${shots}/${name}-${at}.png` })
  const dialog = page.locator("[data-recording-share]")
  try {
    await page.goto(`${origin}/terminals?view=recordings`)
    await page.locator('[data-recording-id="rec_4"] [data-recording-shared="specific_emails"]').waitFor()
    pass(
      `${at}: the list says which recording is shared`,
      (await page.locator("[data-recording-shared]").count()) === 1,
    )

    const share = async (row) => {
      await page
        .locator(`[data-recording-id="${row}"]`)
        .getByRole("button", { name: /^Actions for/ })
        .click()
      await page.getByRole("menuitem", { name: "Share…" }).click()
    }
    await share("rec_2")
    await unlock(dialog)
    const create = dialog.getByRole("button", { name: "Create link" })
    pass(`${at}: nobody chosen makes no link`, await create.isDisabled())
    await dialog.getByLabel("Add people by email or *@domain").fill("bo@example.test,")
    await page.waitForTimeout(300)
    await shot("share-new")
    await create.click()
    const link = dialog.getByRole("button", { name: /^Copy http.*#/ })
    await link.waitFor()
    pass(
      `${at}: the link carries its secret`,
      (await link.innerText()).trim() === `${origin}/r/rsh_AAAAAAAAAAAAAAAAAAAAAA#${secret}`,
    )
    await shot("share-live")

    await dialog.getByRole("button", { name: /^Who can open it/ }).click()
    await page.waitForTimeout(200)
    await shot("share-audience")
    await page.getByRole("menuitemradio", { name: /My team/ }).click()
    await dialog.getByRole("button", { name: "Who can open it: My team" }).click()
    await page.getByRole("menuitemradio", { name: /Anyone with the link/ }).click()
    await dialog.getByLabel("Add people by email or *@domain").waitFor({ state: "detached" })
    await dialog.getByRole("button", { name: /^Ends/ }).click()
    await page.getByRole("menuitemradio", { name: "Never" }).click()
    await dialog.getByRole("button", { name: "Ends: Never" }).waitFor()
    const changes = console_.requests
      .filter((request) => request.method() === "PATCH")
      .map((request) => request.postDataJSON())
    pass(
      `${at}: changes save as they are made`,
      JSON.stringify(changes) === '[{"audience":"team"},{"audience":"public"},{"ttl_seconds":0}]',
      JSON.stringify(changes),
    )
    await dialog.getByRole("button", { name: "Stop sharing" }).click()
    await dialog.waitFor({ state: "detached" })
    pass(
      `${at}: stopping asks the server once`,
      console_.requests.filter((request) => request.method() === "DELETE").length === 1,
    )

    await page.waitForTimeout(300)
    await shot("list")

    for (const [reason, name] of [
      ["plan", "share-free"],
      ["policy", "share-policy"],
    ]) {
      await page.route("**/recordings/rec_3/share", async (route) => {
        const answer = await route.fetch()
        const { data } = await answer.json()
        await route.fulfill({
          json: { data: { ...data, public_refused: reason, emails_refused: reason === "policy" ? "policy" : "" } },
        })
      })
      await share("rec_3")
      if (reason === "plan") {
        await dialog.getByRole("button", { name: /^Who can open it/ }).click()
        await page.getByRole("menuitem", { name: /Anyone with the link.*Upgrade/ }).waitFor()
        pass(`${at}: Free says what an upgrade adds`, true)
        await page.waitForTimeout(200)
      } else
        pass(
          `${at}: a policy that forbids sharing says so`,
          await dialog
            .locator("[data-recording-share-refused]")
            .waitFor()
            .then(
              () => true,
              () => false,
            ),
        )
      await shot(name)
      await page.keyboard.press("Escape")
      if (reason === "plan") await page.keyboard.press("Escape")
      await dialog.waitFor({ state: "detached" })
      await page.unroute("**/recordings/rec_3/share")
    }
  } catch (error) {
    pass(`${at}: sharing`, false, String(error).slice(0, 400))
    await shot("failed")
  }
  await console_.context.close()
}

/** The link's page, for somebody without a session. */
async function visiting(device, colorScheme, at) {
  const shot = (name, of) => shots && of.screenshot({ path: `${shots}/${name}-${at}.png` })
  const visitor = await open({ ...device, colorScheme }, false)
  try {
    const title = visitor.page.locator("[data-shared-recording-title]")
    const notice = (code) => visitor.page.locator(`[data-shared-recording="recording_share_${code}"]`)
    await visitor.page.goto(`${origin}/r/rsh_open#${secret}`)
    await visitor.page.locator('[data-recording-toggle="pause"]').waitFor({ timeout: 30_000 })
    await visitor.page.waitForTimeout(1500)
    await shot("visitor", visitor.page)
    pass(`${at}: a visitor sees the name and the recording`, (await title.innerText()).startsWith("nightly deploy"))
    const opens = visitor.requests.filter((request) => new URL(request.url()).pathname.endsWith("/rsh_open/open"))
    pass(
      `${at}: a whole copy in the bucket plays without asking the machine`,
      opens.length > 0 && opens.every((request) => request.postDataJSON()?.complete === true),
      opens.map((request) => request.postData()).join(" "),
    )
    pass(
      `${at}: nothing of the page is wider than the screen`,
      await visitor.page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth),
    )
    await visitor.page.goto(`${origin}/r/rsh_offline#${secret}`)
    await visitor.page.locator('[data-shared-recording="machine_unavailable"]').waitFor()
    await shot("visitor-offline", visitor.page)
    await visitor.page.goto(`${origin}/r/rsh_gone#${secret}`)
    await notice("ended").waitFor()
    await shot("visitor-ended", visitor.page)
    await visitor.page.goto(`${origin}/r/rsh_other#${secret}`)
    await notice("not_allowed").waitFor()
    await visitor.page.goto(`${origin}/r/rsh_open#${secret.slice(5)}`)
    await visitor.page.locator('[data-shared-recording="incomplete"]').waitFor()

    // Chosen people: sign-in keeps the secret in this tab, and the page puts it back when they return.
    await visitor.page.goto(`${origin}/r/rsh_people#${secret}`)
    await notice("sign_in").waitFor()
    await shot("visitor-sign-in", visitor.page)
    await visitor.context.route("**/auth/sign-in?**", (route) => route.fulfill({ body: "signing in" }))
    await visitor.page.getByRole("button", { name: "Sign in" }).click()
    await visitor.page.waitForURL("**/auth/sign-in?**")
    const asked = new URL(visitor.page.url())
    pass(
      `${at}: sign-in returns to the page, without the secret`,
      asked.searchParams.get("return_to") === "/r/rsh_people" && !asked.href.includes(secret),
    )
    await visitor.page.goto(`${origin}/r/rsh_people`)
    await visitor.page.waitForFunction((hash) => location.hash === hash, `#${secret}`)
    pass(
      `${at}: the tab forgets the kept secret`,
      await visitor.page.evaluate(
        () => !Object.keys(sessionStorage).some((key) => key.startsWith("pb-recording-share")),
      ),
    )
    const told = visitor.requests.filter((request) =>
      `${request.url().split("#")[0]} ${request.postData() ?? ""} ${JSON.stringify(request.headers())}`.includes(
        secret,
      ),
    )
    pass(`${at}: no request carries the secret`, told.length === 0, `${visitor.requests.length} requests`)
    const outside = visitor.requests
      .map((request) => new URL(request.url()))
      .filter(
        (url) => url.origin !== origin && url.hostname !== "bucket.example.test" && url.protocol.startsWith("http"),
      )
    pass(`${at}: the page talks to nobody else`, outside.length === 0, outside.map((url) => url.hostname).join(" "))
  } catch (error) {
    pass(`${at}: the link's page`, false, String(error).slice(0, 400))
    await shot("visitor-failed", visitor.page)
  }
  await visitor.context.close()
}

for (const { name: view, ...device } of views)
  for (const colorScheme of ["dark", "light"])
    await Promise.all([sharing, visiting].map((part) => part(device, colorScheme, `${view}-${colorScheme}`)))
await browser.close()
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
