// G-28: the marketing site, as a stranger. args {marketing, domains, breakDocs}. Every check runs; the failure lists all.
import { randomUUID } from "node:crypto"
import { HarnessError, check, drive, equal, fail, see, textOf, until, where } from "./lib.mjs"
import { getWithRetry, judgeThirdParty } from "./thirdparty.mjs"

const LEGAL = ["terms", "privacy", "acceptable-use", "refunds", "subprocessors", "dpa"]
const PLACEHOLDER = /\b(TODO|TBD|FIXME|XXX|lorem ipsum|coming soon|placeholder text)\b|\{\{[^}]*\}\}|\[(?:insert|your|company|date)[^\]]*\]/i

await drive(async (h) => {
  const site = h.args.marketing
  const domains = h.args.domains
  const page = await h.page({ viewport: { width: 1280, height: 1600 } })
  // sabotage: the docs page is gone
  if (h.args.breakDocs) await h.main.route(/\/docs\/?(\?.*)?$/, (route) => route.fulfill({ status: 404, contentType: "text/html", body: "<html><title>Not found</title><body>Not found</body></html>" }))
  const problems = []
  const thirdPartyDown = [] // someone else's server failing: the link is unchecked, which is neither PASS nor FAIL
  const links = new Map() // absolute url without fragment -> {from, fragments}
  const section = async (name, body) => {
    h.step(name)
    const serverBefore = h.serverErrors.length
    try {
      await body()
      check(h.serverErrors.length === serverBefore, `server errors: ${h.serverErrors.slice(serverBefore).map((e) => `${e.status} ${e.url}`).join("; ")}`)
    } catch (error) {
      problems.push(`${name}: ${error.message.slice(0, 280)}`)
      await h.shot(page, `failed-${problems.length}`)
    }
  }
  const visit = async (path, status = 200) => {
    const response = await page.goto(site + path, { waitUntil: "load" })
    equal(response?.status(), status, `HTTP status of ${path}`)
    const text = await page.locator("body").innerText()
    const placeholder = PLACEHOLDER.exec(text)
    check(!placeholder, `placeholder text "${placeholder?.[0]}" on ${path}: …${text.slice(Math.max(0, (placeholder?.index ?? 0) - 60), (placeholder?.index ?? 0) + 60).replace(/\s+/g, " ")}…`)
    for (const href of await page.locator("a[href]").evaluateAll((anchors) => anchors.map((anchor) => anchor.href))) {
      if (!/^https?:/.test(href)) continue
      const url = new URL(href)
      const fragment = url.hash.slice(1)
      url.hash = ""
      const entry = links.get(url.href) ?? { from: path, fragments: new Set() }
      if (fragment) entry.fragments.add(fragment)
      links.set(url.href, entry)
    }
    return text
  }

  await section("/pricing", async () => {
    const text = await visit("/pricing")
    check(/Free/.test(text) && /Pro/.test(text) && /\$\d/.test(text), "/pricing names no Free and Pro plans with a price")
  })

  await section("/pricing leads to Sign up", async () => {
    await page.goto(site + "/pricing", { waitUntil: "load" })
    const cta = page.getByRole("link", { name: /^(Sign up|Get started|Upgrade to Pro|Create a team)/ }).first()
    await see(page, cta, "a sign-up call to action on /pricing")
    const label = await cta.innerText()
    const popup = h.main.waitForEvent("page", { timeout: 5000 }).catch(() => null)
    await cta.click()
    const target = (await popup) ?? page
    await until(async () => (await target.getByRole("link", { name: "Sign up" }).count()) > 0 || (await target.getByRole("button", { name: "Sign up" }).count()) > 0, 90000, `"${label.trim()}" on /pricing leads to a page offering Sign up`).catch(async (error) => fail(`${error.message}; at ${where(target)}: ${await textOf(target)}`))
    if (target !== page) await target.close()
  })

  await section("/docs quickstart", async () => {
    await visit("/docs")
    const quickstart = page.locator('section[aria-label="Quickstart"]').first()
    await see(page, quickstart, "the Quickstart section of /docs", 15000)
    check((await quickstart.innerText()).length > 100, "the Quickstart section is nearly empty")
    check((await quickstart.locator("code, pre").count()) > 0, "the Quickstart shows no command")
  })

  await section("/status", async () => {
    const response = await page.goto(site + "/status", { waitUntil: "load" })
    // a static redirect page answers 200 and then moves on
    await page.waitForURL((url) => url.hostname !== new URL(site).hostname, { timeout: 20000 }).catch(() => {})
    check(response && response.status() < 400, `/status answered ${response?.status()}`)
    await until(async () => /status|operational|incident|uptime/i.test(await page.locator("body").innerText()), 30000, `the status page shows a status at ${where(page)}`)
    const text = await page.locator("body").innerText()
    check(!PLACEHOLDER.test(text), `placeholder text on the status page: ${PLACEHOLDER.exec(text)?.[0]}`)
    links.set(page.url().split("#")[0], { from: "/status", fragments: new Set() })
  })

  for (const slug of LEGAL) {
    await section(`/legal/${slug}/`, async () => {
      const text = await visit(`/legal/${slug}/`)
      check((await page.locator("h1").first().innerText()).trim().length > 0, "no title")
      check((await page.locator("time[datetime]").count()) > 0, "no dated revision")
      check(text.length > 1200, `only ${text.length} characters of text`)
    })
  }
  await section("/report-abuse/", async () => {
    check((await visit("/report-abuse/")).length > 200, "the report-abuse page is nearly empty")
  })
  await section("/", async () => {
    await visit("/")
  })

  await section("the 404 page", async () => {
    const response = await page.goto(`${site}/no-such-page-${randomUUID().slice(0, 8)}`, { waitUntil: "load" })
    equal(response?.status(), 404, "the status of an unknown address")
    await see(page, page.getByText("The link may be old, or the address mistyped."), "the 404 page's explanation", 15000)
    await see(page, page.getByRole("link", { name: "Home" }), "the way back home on the 404 page", 15000)
  })

  await section(`every link on those pages`, async () => {
    const broken = []
    const unverified = []
    const ours = (url) => new URL(url).origin === new URL(site).origin
      || domains.some((domain) => new URL(url).hostname === domain || new URL(url).hostname.endsWith(`.${domain}`))
    const bodies = new Map()
    const queue = [...links.entries()]
    check(queue.length >= 10, `only ${queue.length} links were found`)
    const worker = async () => {
      for (let item = queue.shift(); item; item = queue.shift()) {
        const [url, { from, fragments }] = item
        let status = 0
        let text = ""
        try {
          if (h.args.breakDocs && /\/docs\/?$/.test(new URL(url).pathname)) status = 404
          else {
            const answer = await getWithRetry(async (target) => {
              const response = await page.request.get(target, { failOnStatusCode: false, timeout: 30000, maxRedirects: 10 })
              return { status: response.status(), text: fragments.size && response.status() < 400 ? await response.text() : "" }
            }, url)
            status = answer.status
            text = answer.text
          }
        } catch (error) {
          status = 0
          text = error.message.split("\n")[0]
        }
        bodies.set(url, status)
        if (status >= 200 && status < 400) {
          // an in-page anchor on our own site must exist; app routes behind sign-in render client side and are skipped
          if (ours(url) && new URL(url).origin === new URL(site).origin)
            for (const fragment of fragments) if (text && !new RegExp(`\\sid=["']?${fragment.replace(/[^\w-]/g, ".")}["'\\s>]`).test(text)) broken.push(`${url}#${fragment} (from ${from}): no such anchor`)
        } else if (!ours(url) && judgeThirdParty(url, status) === "unverified") unverified.push(`${url} ${status}`)
        else if (!ours(url) && judgeThirdParty(url, status) === "down") thirdPartyDown.push(`${url} (from ${from}): ${status}`)
        else broken.push(`${url} (from ${from}): ${status || text}`)
      }
    }
    await Promise.all([worker(), worker(), worker(), worker()])
    h.unverified = unverified
    check(broken.length === 0, `broken links: ${broken.slice(0, 8).join(" ; ")}`)
  })

  if (problems.length) fail(`${problems.length} site checks failed: ${problems.join(" || ")}`)
  if (thirdPartyDown.length) throw new HarnessError(`a third party's server failed, so its links are unchecked: ${thirdPartyDown.slice(0, 5).join(" ; ")}`)
  return { links: links.size, unverified: h.unverified ?? [] }
})
