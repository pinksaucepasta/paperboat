// G-18: public temporary and lasting tunnel addresses opened in a browser. args {urls, marker, who: "stranger"|"owner"}.
// A stranger must reach the sign-in page (never a 5xx, never the origin); the signed-in owner reaches the origin.
import { check, drive, fail, textOf, until, where } from "./lib.mjs"
import { atSignIn } from "./pages.mjs"

await drive(async (h) => {
  const { urls, marker, who } = h.args
  const page = await h.page()
  const problems = []
  for (const [kind, url] of Object.entries(urls)) {
    h.step(`${who}: ${kind}`)
    const documents = [] // every top-level document status and host on the way
    const watch = (response) => {
      if (response.request().isNavigationRequest() && response.frame() === page.mainFrame()) documents.push({ status: response.status(), url: new URL(response.url()) })
    }
    page.on("response", watch)
    const serverBefore = h.serverErrors.length
    try {
      let leaked = false
      const body = async () => (await page.content().catch(() => "")).includes(marker)
      await page.goto(url, { waitUntil: "domcontentloaded" })
      if (who === "stranger") {
        await until(async () => {
          if (await body()) leaked = true
          return leaked || (await atSignIn(h, page))
        }, 60000, `the stranger reaches a sign-in page`).catch(async (error) => fail(`${error.message}; at ${where(page)}: ${await textOf(page)}`))
        await page.waitForTimeout(3000)
        check(!leaked && !(await body()), "the signed-out visitor was shown the origin")
        check(await atSignIn(h, page), `the sign-in page did not stay: at ${where(page)}`)
        const last = documents[documents.length - 1]
        check(last && last.status < 500, `the sign-in document answered ${last?.status}`)
      } else {
        await until(body, 90000, "the signed-in owner is shown the origin").catch(async (error) => fail(`${error.message}; at ${where(page)}: ${await textOf(page)}`))
        const last = [...documents].reverse().find((entry) => entry.url.host === new URL(url).host)
        check(last && last.status === 200, `the owner's document on ${new URL(url).host} answered ${last?.status}`)
      }
      const failed = documents.filter((entry) => entry.status >= 500)
      check(failed.length === 0 && h.serverErrors.length === serverBefore, `5xx on the way: ${[...failed.map((entry) => `${entry.status} ${entry.url.host}${entry.url.pathname}`), ...h.serverErrors.slice(serverBefore).map((e) => `${e.status} ${e.url} ${e.reference}`)].slice(0, 4).join("; ")}`)
    } catch (error) {
      problems.push(`${who} ${kind}: ${error.message.slice(0, 400)}`)
      await h.shot(page, `failed-${kind}`)
    } finally {
      page.off("response", watch)
    }
  }
  if (problems.length) fail(problems.join(" || "))
  return { ok: true }
})
