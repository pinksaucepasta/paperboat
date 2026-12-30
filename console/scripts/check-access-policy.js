// Browser check for F18-09 (workspace Access page and its API tokens tab). Paste into the
// console of a signed-in tab, in the workspace under test (personal or a team you own or admin).
//
// On /access: the policy's three tabs (the page opens on Policy file), the
// editor holding the saved file, a broken draft getting inline errors (path and code) from
// .../policy/validate and a fixed one getting none, Test answering what POST .../policy/explain
// answers, and History listing what .../policy/versions lists. With `window.__save = true` it also
// saves a comment-only change (no access change, so no confirm) and restores the previous version
// from History, leaving the file as it was with two new versions.
//
// On /access?tab=tokens: creates a scoped token named check-<random> on the Create token page, checks the secret
// is shown once and the token is listed with its scope, revokes it and checks it reads Revoked with the Revoked and expired filter. The secret
// is never printed or kept in the steps. Prints the steps.
;(async () => {
  const save = window.__save
  delete window.__save
  const steps = []
  const pass = (step, ok, detail = "") => steps.push({ step, ok, detail })
  window.__checkSteps = steps
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
  const until = async (test, ms = 20000) => {
    const end = Date.now() + ms
    while (Date.now() < end) {
      const found = await test()
      if (found) return found
      await sleep(300)
    }
    return null
  }
  // The console is reached over a tunnel that drops a request now and then.
  const call = async (path, init) => {
    for (let attempt = 0; ; attempt++) {
      try {
        const response = await fetch(`/api/v1/${path}`, { signal: AbortSignal.timeout(8000), ...init })
        return { status: response.status, data: (await response.json()).data }
      } catch (error) {
        if (attempt >= 4) throw error
        await sleep(600)
      }
    }
  }
  const post = (path, body) =>
    call(path, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body) })
  const button = (root, test) => [...root.querySelectorAll("button")].find((b) => test(b.textContent.trim()))
  const tab = (name) => button(document, (t) => t.replace(/•$/, "").trim() === name)
  const dialog = () => document.querySelector("[role=dialog], [role=alertdialog]")
  const type = (element, value) => {
    const proto = element instanceof HTMLTextAreaElement ? HTMLTextAreaElement : HTMLInputElement
    Object.getOwnPropertyDescriptor(proto.prototype, "value").set.call(element, value)
    element.dispatchEvent(new Event("input", { bubbles: true }))
  }

  const workspaces = (await call("workspaces")).data.items
  const chosen = document.cookie.match(/(?:^|;\s*)pb-workspace=([a-z0-9-]{1,63})/)?.[1] ?? "personal"
  const ws = (workspaces.find((w) => w.id === chosen) ?? workspaces.find((w) => w.kind === "personal")).id
  const base = `workspaces/${encodeURIComponent(ws)}`

  if (new URLSearchParams(location.search).get("tab") === "tokens") return tokens()

  const policy = await call(`${base}/policy`)
  pass("the server answers GET policy", policy.status === 200, `status ${policy.status}`)
  if (policy.status !== 200) {
    const unavailable = await until(() => /isn't available on this server yet/.test(document.body.innerText))
    pass("the page says the policy isn't available yet", Boolean(unavailable))
    return steps
  }
  for (const name of ["Policy file", "Test", "History"])
    pass(`the ${name} tab is on the page`, Boolean(await until(() => tab(name))))

  // Policy file: the saved text, and inline errors for a broken draft.
  tab("Policy file").click()
  const area = await until(() => document.querySelector("textarea[aria-label='Policy file']"))
  pass("the editor holds the saved file", area?.value === policy.data.policy)
  const editable = policy.data.can_edit === "all"
  pass("the editor is read-only unless you can edit", area?.readOnly === !editable, policy.data.can_edit)
  if (editable) {
    type(area, policy.data.policy.replace(/\{/, '{"no_such_field": 1,'))
    const invalid = await until(() => document.querySelector("[data-policy-validation=invalid]"))
    pass("a broken draft shows errors inline", Boolean(invalid))
    pass("the error names its path and code", /unknown_field/.test(invalid?.innerText ?? ""), invalid?.innerText ?? "")
    button(document, (t) => t === "Discard").click()
    pass(
      "discarding brings back a valid file",
      Boolean(await until(() => document.querySelector("[data-policy-validation=valid]"))),
    )
  }

  // Test: the page's answer is the server's.
  tab("Test").click()
  // The Test form is the one holding the target (other forms can come first on the page).
  const form = await until(() => document.querySelector("#test-target")?.closest("form"))
  const valueOf = (name) => document.querySelector(`input[name="${name}"]`)?.value ?? ""
  const who = policy.data.names.users[0] // whom the form starts with
  const target = valueOf("target")
  const action = valueOf("action")
  if (form && who && target) {
    button(form, (t) => t === "Test").click()
    const shown = await until(() => document.querySelector("[data-decision]"))
    const expected = await post(`${base}/policy/explain`, { src: `user:${who}`, dst: target, action })
    const want = expected.data?.decision?.allowed ? "allowed" : "denied"
    pass("Test answers what explain answers", shown?.dataset.decision === want, `${who} ${action} ${target}: ${want}`)
  } else pass("Test has someone and something to test", false)
  pass("the file's tests result is shown", Boolean(await until(() => document.querySelector("[data-policy-tests]"))))

  // History: the server's versions.
  tab("History").click()
  const versions = (await call(`${base}/policy/versions`)).data.items
  const rows = await until(() => document.querySelectorAll("[data-version]").length === versions.length)
  pass("History lists every version", Boolean(rows), `${versions.length} versions`)
  // An earlier version whose file differs from the current one, opened and compared.
  let earlier = null
  for (const { version } of versions) {
    if (version === policy.data.version) continue
    if ((await call(`${base}/policy?version=${version}`)).data.policy !== policy.data.policy) {
      earlier = version
      break
    }
  }
  if (earlier !== null) {
    const row = document.querySelector(`[data-version="${earlier}"]`)
    button(row, (t) => t === "Diff")?.click()
    // The diff draws in the library's shadow root: removed or added lines, with the grammar's colours on their words.
    const drawn = await until(() => {
      const root = row.querySelector("[data-policy-diff] diffs-container")?.shadowRoot
      return root?.querySelector("[data-line-type^='change-'] span[style]") && root
    })
    pass("Diff compares an earlier version with the current file", Boolean(drawn), `v${earlier}`)
    button(row, (t) => t === "Hide diff")?.click()
  }

  if (save && editable) {
    const before = policy.data.version
    tab("Policy file").click()
    const editor = await until(() => document.querySelector("textarea[aria-label='Policy file']"))
    type(editor, `// check-access-policy ${Date.now()}\n${policy.data.policy}`)
    button(document, (t) => t === "Review changes").click()
    const review = await until(() => /Nobody gains or loses access/.test(dialog()?.innerText ?? "") && dialog())
    pass("a comment-only change changes no access", Boolean(review))
    button(dialog(), (t) => t === "Save")?.click()
    const saved = await until(async () => (await call(`${base}/policy`)).data.version === before + 1, 15000)
    pass("Save stores a new version", Boolean(saved))
    tab("History").click()
    const row = await until(() => document.querySelector(`[data-version="${before}"]`))
    button(row, (t) => t === "Restore")?.click()
    await until(() => dialog())
    button(dialog(), (t) => t.startsWith("Restore"))?.click()
    const restored = await until(async () => {
      const now = (await call(`${base}/policy`)).data
      return now.version === before + 2 && now.policy === policy.data.policy
    }, 15000)
    pass("Restore brings back the earlier file as a new version", Boolean(restored))
  }
  return steps

  async function tokens() {
    const list = await call(`${base}/api-tokens`)
    pass("the server answers GET api-tokens", list.status === 200, `status ${list.status}`)
    if (list.status !== 200) return steps
    const name = `check-${Math.random().toString(36).slice(2, 8)}`
    // Every token of one state, across the server's pages.
    const all = async (state) => {
      const found = []
      for (let cursor = ""; ;) {
        const page = (
          await call(`${base}/api-tokens?limit=50&state=${state}${cursor && `&cursor=${encodeURIComponent(cursor)}`}`)
        ).data
        found.push(...page.items)
        if (!(cursor = page.next_cursor)) return found
      }
    }
    // Creating a token is its own page, one form: a name, Custom, one permission on all machines; then the secret once.
    document.querySelector('main a[href$="/access/tokens/new"]').click()
    type(await until(() => document.querySelector("#token-name")), name)
    ;(await until(() => button(document, (t) => t === "Create token"))).click()
    pass(
      "an unfinished form says what is missing",
      Boolean(await until(() => /Choose what the token can do/.test(document.querySelector("main").innerText))),
    )
    ;[...document.querySelectorAll('[role=radiogroup][aria-label="Access"] label')]
      .find((l) => l.textContent.startsWith("Custom"))
      .click()
    const allow = await until(() => document.querySelector('[role=checkbox][aria-label="Run commands"]'))
    pass(
      "the scope picker lists machines and actions",
      Boolean(allow) && Boolean(document.querySelector('[role=radiogroup][aria-label="Machines"]')),
    )
    allow.click()
    await until(() => allow.getAttribute("aria-checked") === "true")
    ;(await until(() => button(document, (t) => t === "Create token"))).click()
    const secret = await until(() => document.querySelector("main [data-secret]")?.textContent)
    pass("the secret is shown once", /^pbat_/.test((secret ?? "").trim()))
    pass("it says it is not shown again", /won’t see it again/.test(document.querySelector("main").innerText))
    const done = () => button(document.querySelector("main"), (t) => t === "Done")
    pass("Done waits for “I saved it”", done().disabled)
    ;[...document.querySelectorAll("main label")].find((l) => l.textContent.trim() === "I saved it").click()
    ;(await until(() => done() && !done().disabled && done())).click()
    const row = await until(() => document.querySelector(`[data-token="${name}"]`))
    pass("the new token is listed", Boolean(row))
    const created = (await all("active")).find((t) => t.name === name)
    pass("the server has it, scoped", Boolean(created) && created.scope?.length === 1)
    // The list may have re-rendered since the row was found: click the current row's button.
    button(document.querySelector(`[data-token="${name}"]`), (t) => t === "Revoke")?.click()
    const confirm = await until(() => dialog() && button(dialog(), (t) => t === "Revoke token"))
    pass("revoking asks for confirmation", Boolean(confirm))
    if (!confirm) return steps
    confirm.click()
    // A revoked token leaves the list; the "Revoked and expired" filter has it.
    const gone = await until(() => !document.querySelector(`[data-token="${name}"]`))
    button(document, (t) => t === "Filter").click()
    ;(
      await until(() =>
        [...document.querySelectorAll("[role=menuitemradio]")].find(
          (item) => item.textContent.trim() === "Revoked and expired",
        ),
      )
    ).click()
    const revoked = await until(() => {
      button(document, (t) => t === "Load more")?.click()
      return /Revoked/.test(document.querySelector(`[data-token="${name}"]`)?.innerText ?? "")
    }, 30000)
    pass("revoking marks it Revoked", Boolean(gone) && Boolean(revoked))
    const after = (await all("ended")).find((t) => t.name === name)
    pass("the server has it revoked", Boolean(after?.revoked_at))
    return steps
  }
})()
