// Browser check for Files, one machine at a time. Run in a signed-in tab (e.g. a headless
// Chromium). window.__online: an online machine id whose Inbox holds window.__file (sent with
// `pb send --to <machine>`); window.__offline: an offline machine id. Checks: /files without a
// machine lists the machines to choose from; ?machine=<online> lists the file (read
// from the machine itself over the page's encrypted channel); ?machine=<offline> says "<name> is offline"
// and lists nothing; the server is asked for a ticket only, never for the Inbox. Prints the steps.
// With window.__content (the file's exact text) clicking the file must save exactly that; with window.__delete
// the file is then removed through its row menu and its confirm dialog, and must be gone from the list (the caller looks
// on the machine). Without them nothing is changed.
;(async () => {
  const steps = []
  const pass = (step, ok, detail = "") => steps.push({ step, ok, detail })
  window.__checkSteps = steps
  const { __online: online, __offline: offline, __file: name } = window
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
  const until = async (test, ms = 30000) => {
    const end = Date.now() + ms
    while (Date.now() < end) {
      const found = await test()
      if (found) return found
      await sleep(300)
    }
    return null
  }
  const main = () =>
    [...document.querySelectorAll("main main")].find((e) => e.offsetParent !== null) ?? document.querySelector("main")
  const text = () => main().innerText.replace(/\s+/g, " ")
  const asked = []
  const realFetch = window.fetch
  window.fetch = (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href)
    if (url.pathname.startsWith("/api/v1/")) asked.push(url.pathname)
    return realFetch(input, init)
  }
  try {
    window.next.router.push("/files")
    pass(
      "without a machine it lists the machines to choose from",
      Boolean(await until(() => main().querySelector(`a[href*="machine=${online}"]`))),
    )
    window.next.router.push(`/files?machine=${online}`)
    const row = await until(() => [...main().querySelectorAll("tbody tr")].find((tr) => tr.innerText.includes(name)))
    pass("an online machine's Inbox lists its file", Boolean(row), row?.innerText.replace(/\s+/g, " ").slice(0, 100))
    pass(
      "the page asked the server for a ticket to that machine",
      asked.some((path) => path === `/api/v1/machines/${online}/browser-ticket`),
    )
    window.next.router.push(`/files?machine=${offline}`)
    const off = await until(() => main().querySelector("[data-inbox-offline]") && / is offline/.test(text()))
    pass(
      "an offline machine says so and lists nothing",
      Boolean(off) && !main().querySelector("tbody tr"),
      text().slice(0, 120),
    )
    pass(
      "no Inbox request goes to the server",
      !asked.some((path) => /\/inbox(\/|$)/.test(path)),
      asked.filter((path) => path.includes("inbox")).join(" "),
    )
    if (window.__content) {
      window.next.router.push(`/files?machine=${online}`)
      const file = await until(() => main().querySelector(`button[title="Download ${name}"]`))
      const saved = []
      const realURL = URL.createObjectURL
      URL.createObjectURL = (blob) => (saved.push(blob), realURL.call(URL, blob))
      file?.click()
      const blob = await until(() => saved[0])
      URL.createObjectURL = realURL
      pass(
        "the file's download returns its exact content",
        (await blob?.text()) === window.__content,
        blob ? `${blob.size} bytes` : "nothing was saved",
      )
    }
    if (window.__delete) {
      const rowOf = () => [...main().querySelectorAll("tbody tr")].find((tr) => tr.innerText.includes(name))
      const menu = rowOf()?.querySelector(`button[aria-label="Actions for ${name}"]`)
      menu?.click()
      const item = await until(() =>
        [...document.querySelectorAll('[role="menuitem"]')].find((e) => e.textContent.trim() === "Delete"),
      )
      item?.click()
      const confirm = await until(() =>
        [...document.querySelectorAll('[role="dialog"], [role="alertdialog"]')]
          .flatMap((d) => [...d.querySelectorAll("button")])
          .find((b) => b.textContent.trim() === "Delete"),
      )
      confirm?.click()
      pass(
        "Delete asks for confirmation and removes the file from the list",
        Boolean(await until(() => !rowOf())),
        item && confirm ? "" : "menu or confirm button not found",
      )
    }
  } finally {
    window.fetch = realFetch
  }
  return steps
})()
