// A team's company sign-in in the browser: the team's own page for every visitor, the way back, the set-up step by step, the
// review before Require SSO, and approving a token and an agent. With pictures of each page, light and dark, wide and on a
// phone. Against tools/pages-stub.mjs, whose answers for this one team are replaced here:
//   ORIGIN=<console on the stub> PW_CHROMIUM=<chromium> [PW_MODULE=<…>] [SHOTS=<dir>] node tools/check-company-sign-in.mjs
import { mkdirSync } from "node:fs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const shots = process.env.SHOTS
if (shots) mkdirSync(shots, { recursive: true })
const browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
let failed = 0
const expect = (ok, what) => {
  if (!ok) throw new Error(what)
}

const domain = {
  domain: "acme.test",
  source: "dns",
  record_name: "_paperboat-company.acme.test",
  record_value: "paperboat-company=9f3c1b7a5e2d4c6f8a0b1c2d3e4f5a6b",
}
const provider = (kind = "okta") => ({
  kind,
  issuer: "https://acme.okta.example.test",
  client_id: "0oa1b2c3d4e5f6g7h8i9",
  changed_at: "2026-12-30T09:00:00Z",
})
const identity = (sso = {}, over = {}) => ({
  organization: false,
  can_manage: true,
  can_map_admins: true,
  setup_link: null,
  paid: true,
  saml_addon: false,
  sso: {
    connections: [],
    domains: [],
    required: false,
    session_seconds: 86400,
    session_min_seconds: 60,
    session_max_seconds: 2592000,
    jit: false,
    exempt: [],
    exempt_max: 5,
    kind: "",
    allow_private_accounts: false,
    oidc: null,
    oidc_untested: null,
    callback_url: `${origin}/login/team/acme/callback`,
    sign_out_url: "https://api.example.test/v1/auth/teams/acme/sign-out",
    sign_in_url: `${origin}/login/team/acme`,
    ...sso,
  },
  directory: {
    enabled: false,
    source: "",
    google: null,
    tested: null,
    base_url: "https://api.example.test/scim/v2",
    tokens: [],
    others_made: [],
    users: 0,
    groups: [],
    mapped_only: false,
  },
  ...over,
})
const live = { kind: "oidc", oidc: provider(), domains: [{ ...domain, state: "verified" }] }

/** Opens a page with the team's answers replaced: `answers` maps "METHOD path" to data, or to { refused, code, details }. */
async function step(name, answers, run, workspace = "acme") {
  for (const [view, viewport, colorScheme] of [
    ["wide-light", { width: 1440, height: 900 }, "light"],
    ["wide-dark", { width: 1440, height: 900 }, "dark"],
    ["phone-light", { width: 360, height: 780 }, "light"],
    ["phone-dark", { width: 360, height: 780 }, "dark"],
  ]) {
    const context = await browser.newContext({ viewport, colorScheme, reducedMotion: "reduce" })
    await context.addCookies([
      { name: "pb-dev-session", value: "rows", url: origin },
      { name: "pb-workspace", value: workspace, url: origin },
    ])
    const page = await context.newPage()
    page.setDefaultTimeout(60_000)
    const sent = []
    const table = { ...answers }
    await page.route(
      /\/api\/v1\/(auth\/(teams|device)|teams\/acme\/(identity|agents)|workspaces\/acme\/api-tokens\/|machine-enrollments|mcp-clients\/|setup-link)/,
      async (route) => {
        const request = route.request()
        const { pathname } = new URL(request.url())
        const at = `${request.method()} ${pathname.replace("/api/v1/", "")}`
        if (request.method() !== "GET") sent.push([at, request.postDataJSON()])
        if (!(at in table)) return route.continue()
        const answer = typeof table[at] === "function" ? table[at](request.postDataJSON()) : table[at]
        if (answer.refused)
          return route.fulfill({
            status: answer.refused,
            json: { error: { code: answer.code, message: answer.message, details: answer.details } },
          })
        return route.fulfill({ json: { data: answer } })
      },
    )
    // The company's page itself is not ours: arriving there is enough.
    await page.route(/idp\.example\.test/, (route) =>
      route.fulfill({ contentType: "text/html", body: "<h1>Company</h1>" }),
    )
    const picture = async (what) => {
      const wide = await page.evaluate(
        () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
      )
      expect(wide <= 0, `${what} is ${wide} px wider than the screen`)
      if (shots) await page.screenshot({ path: `${shots}/company-${what}-${view}.png`, fullPage: true })
    }
    try {
      await run({ page, sent, table, picture })
      console.log(`PASS  ${name} (${view})`)
    } catch (error) {
      failed++
      console.log(`FAIL  ${name} (${view}): ${error.message.split("\n")[0]} (at ${page.url()})`)
      if (shots) await page.screenshot({ path: `${shots}/FAILED-company-${view}-${failed}.png` }).catch(() => {})
    }
    await context.close()
  }
}
const button = (page, name) => page.getByRole("button", { name, exact: true })
const same = (got, wanted) => expect(JSON.stringify(got) === JSON.stringify(wanted), `got ${JSON.stringify(got)}`)

const entrance = (next, over = {}) => ({
  "GET auth/teams/acme": { team_id: "acme", name: "Acme", kind: "oidc", next, email: "ana@example.test", ...over },
  "POST auth/teams/acme/start": { url: "https://idp.example.test/authorize" },
})
const visit = (page, path) => page.goto(origin + path)

await step("a work address leads to its team, and only its domain is sent", entrance("sign_in"), async (t) => {
  t.table["GET auth/teams"] = {
    refused: 404,
    code: "company_sign_in_off",
    message: "No company sign-in is set up for this address.",
  }
  const asked = []
  t.page.on("request", (request) => {
    const url = new URL(request.url())
    if (url.pathname === "/api/v1/auth/teams") asked.push(url.search)
  })
  await t.page.context().clearCookies()
  await visit(t.page, "/login/team?return_to=%2Ftunnels")
  await t.page.getByLabel("Work email").fill("ana@unknown.example.test")
  await button(t.page, "Continue").click()
  await t.page.getByText("No company sign-in is set up for this address.").waitFor()
  const usual = await button(t.page, "Sign in another way").getAttribute("href")
  expect(usual === "/auth/sign-in?return_to=%2Ftunnels", `Sign in another way leads to ${usual}`)
  await t.picture("find-team")
  t.table["GET auth/teams"] = { refused: 400, code: "company_domain_invalid", message: "Enter your company's domain." }
  await t.page.getByLabel("Work email").fill("ana@acme")
  await button(t.page, "Continue").click()
  await t.page.getByText("Enter your full work email.").waitFor()
  t.table["GET auth/teams"] = { team_id: "acme" }
  await t.page.getByLabel("Work email").fill("ana@Acme.example.test")
  await button(t.page, "Continue").click()
  await t.page.waitForURL(`${origin}/login/team/acme?return_to=%2Ftunnels`)
  same(asked, ["?domain=unknown.example.test", "?domain=acme", "?domain=Acme.example.test"])
})
await step("the team's page shows the open account and goes to the company with it", entrance("sign_in"), async (t) => {
  await visit(t.page, "/login/team/acme")
  await button(t.page, "Sign in with Acme").waitFor()
  await t.page.getByText("ana@example.test").waitFor() // once the account says that it does not hide it
  const another = await t.page.getByRole("button", { name: "Use another" }).getAttribute("href")
  expect(another === "/auth/switch?return_to=%2Flogin%2Fteam%2Facme", `Use another leads to ${another}`)
  await t.picture("sign-in")
  await button(t.page, "Sign in with Acme").click()
  await t.page.waitForURL(/idp\.example\.test/)
  same(t.sent, [["POST auth/teams/acme/start", { account: "this" }]])
})
await step(
  "a visitor who is not signed in gets the one button",
  entrance("sign_in", { email: undefined }),
  async (t) => {
    await visit(t.page, "/login/team/acme")
    await button(t.page, "Sign in with Acme").click()
    await t.page.waitForURL(/idp\.example\.test/)
    same(t.sent, [["POST auth/teams/acme/start", { account: "work" }]])
  },
)
await step("somebody with a private account chooses once", entrance("choose"), async (t) => {
  await visit(t.page, "/login/team/acme?invitation=inv_1")
  await button(t.page, "Join Acme with this account").waitFor()
  const another = await t.page.getByRole("button", { name: "Use another" }).getAttribute("href")
  expect(another?.endsWith("%3Finvitation%3Dinv_1"), `Use another forgets the invitation: ${another}`)
  await t.picture("choose")
  await button(t.page, "Use a separate work account").click()
  await t.page.waitForURL(/idp\.example\.test/)
  same(t.sent, [["POST auth/teams/acme/start", { account: "work", invitation: "inv_1" }]])
})
await step("a team that only allows work accounts says so and goes on with one", entrance("work_only"), async (t) => {
  await visit(t.page, "/login/team/acme")
  await t.page.getByText("Acme only allows work accounts.").waitFor()
  await t.picture("work-only")
  await button(t.page, "Use a work account").click()
  await t.page.waitForURL(/idp\.example\.test/)
  same(t.sent, [["POST auth/teams/acme/start", { account: "work" }]])
})
await step("no access is said at once, without a way to the company", entrance("no_access"), async (t) => {
  await visit(t.page, "/login/team/acme")
  await t.page.getByText("This account has no access to Acme.").waitFor()
  await t.picture("no-access")
  expect((await button(t.page, "Sign in with Acme").count()) === 0, "it still offers the company")
})
await step("after the way back the page says to go back to pb or the app", entrance("signed_in"), async (t) => {
  t.table["POST auth/teams/acme/callback"] = { state: "signed_in", team_id: "acme" }
  await visit(t.page, "/login/team/acme/callback?code=code-FIXTURE&state=state-FIXTURE")
  await t.page.getByText("You can go back to pb or the app.").waitFor()
  same(t.sent, [["POST auth/teams/acme/callback", { code: "code-FIXTURE", state: "state-FIXTURE" }]])
  await t.picture("signed-in")
})
await step("a page that sent the person there gets them back", entrance("signed_in"), async (t) => {
  await visit(t.page, "/login/team/acme?return_to=%2Ftunnels")
  await t.page.waitForURL(`${origin}/tunnels`)
})
await step("another site is no place to go back to", entrance("signed_in"), async (t) => {
  await visit(t.page, "/login/team/acme?return_to=https%3A%2F%2Fevil.example.test%2F")
  await button(t.page, "Open Acme").waitFor()
  expect(t.page.url().startsWith(origin), t.page.url())
})
await step("while the seat is bought the page waits and goes on by itself", entrance("joining"), async (t) => {
  await visit(t.page, "/login/team/acme")
  await t.page.getByRole("heading", { name: "Acme is adding you" }).waitFor()
  await t.picture("joining")
  Object.assign(t.table, entrance("signed_in"))
  await button(t.page, "Open Acme").waitFor()
})
await step(
  "a failed way back says why and starts again",
  {
    "POST auth/teams/acme/callback": {
      refused: 409,
      code: "company_connected_elsewhere",
      message: "This work account is connected to another Paperboat account in this team. Sign in with that one.",
    },
  },
  async (t) => {
    await visit(t.page, "/login/team/acme/callback?code=c&state=s")
    await t.page.getByText("This work account is connected to another").waitFor()
    await t.picture("failed")
  },
)

for (const [who, email, href] of [
  ["nobody signed in", undefined, "/auth/sign-in?reauth=1&return_to=%2Flogin%2Fteam%2Facme"],
  ["another account open", "ana@example.test", "/auth/switch?return_to=%2Flogin%2Fteam%2Facme"],
])
  await step(
    `an account the company did not make is signed in to first (${who})`,
    {
      ...entrance("sign_in", { email }),
      "POST auth/teams/acme/callback": {
        refused: 409,
        code: "company_account_first",
        message: "You already have a Paperboat account.",
        details: { email: "ben@acme.test" },
      },
    },
    async (t) => {
      await visit(t.page, "/login/team/acme/callback?code=c&state=s")
      // Signed out, the address is shown on a click only.
      if (!email) await t.page.getByTitle("Show email").click()
      await t.page.getByText("ben@acme.test").waitFor()
      const link = t.page.getByRole("button", { name: "Sign in", exact: true })
      await t.page.waitForTimeout(300)
      expect((await link.getAttribute("href")) === href, `Sign in leads to ${await link.getAttribute("href")}`)
      if (!email) await t.picture("account-first")
    },
  )

const confirmFirst = {
  refused: 403,
  code: "confirm_email_first",
  message: "Confirm your email first: sign in once with ben@acme.test.",
  details: { email: "ben@acme.test", console_url: `${origin}/auth/sign-in?reauth=1` },
}
await step(
  "an account the company made confirms its email before a computer is approved",
  {
    "GET auth/device/requests/ABCD-2345": {
      user_code: "ABCD-2345",
      client_label: "studio",
      device_type: "desktop",
      os: "linux",
      scopes: [],
      issued_at: "2026-12-31T09:00:00Z",
      expires_at: "2026-12-31T09:10:00Z",
      state: "pending",
      issuer: origin,
      account: { id: "usr_ben", email: "ben@acme.test", display_name: "Ben" },
      enroll: true,
      requested_workspace: "",
      workspace_id: "",
      confirm_email: true,
    },
  },
  async (t) => {
    await visit(t.page, "/cli/authorize?code=ABCD-2345")
    await t.page.getByText("Confirm your email first").waitFor()
    const href = await button(t.page, "Sign in").getAttribute("href")
    expect(
      href === "/auth/sign-in?reauth=1&return_to=%2Fcli%2Fauthorize%3Fcode%3DABCD-2345",
      `Sign in leads to ${href}`,
    )
    await t.picture("confirm-email")
  },
)
await step("the same for an install command", { "POST machine-enrollments": confirmFirst }, async (t) => {
  await visit(t.page, "/")
  await button(t.page, "Add machine").first().click()
  await t.page.getByText(confirmFirst.message).waitFor()
  await t.page.waitForTimeout(400)
  await t.picture("confirm-email-command")
  await t.page.route(/\/auth\/sign-in/, (route) =>
    route.fulfill({ contentType: "text/html", body: "<h1>Sign in</h1>" }),
  )
  await button(t.page, "Sign in").click()
  await t.page.waitForURL(/\/auth\/sign-in\?reauth=1&return_to=%2F$/)
})

await step(
  "another provider gets the sign-out address too",
  { "GET teams/acme/identity": identity({ domains: [{ ...domain, state: "verified" }] }) },
  async ({ page, picture }) => {
    await visit(page, "/team/sign-in?team=acme&step=settings&provider=other")
    await page.getByText(`${origin}/login/team/acme/callback`).waitFor()
    await page.getByText("Sign-out address", { exact: true }).waitFor()
    await page.getByText("https://api.example.test/v1/auth/teams/acme/sign-out").waitFor()
    await button(page, "Copy sign-out address").waitFor()
    await picture("setup-3-settings-other")
  },
)

await step("setting it up: provider, domain, settings, test", { "GET teams/acme/identity": identity() }, async (t) => {
  const { page, table, picture, sent } = t
  const set = (value) => (table["GET teams/acme/identity"] = value)
  await visit(page, "/team/sign-in?team=acme")
  await button(page, "Choose Okta").waitFor()
  await picture("setup-1-provider")
  await button(page, "Choose Okta").click()

  table["POST teams/acme/identity/domains"] = () => set(identity({ domains: [{ ...domain, state: "pending" }] }))
  await page.getByLabel("Domain", { exact: true }).fill("https://Acme.test/")
  await button(page, "Add domain").click()
  await page.getByText(domain.record_value).waitFor()
  expect(await button(page, "Continue").isDisabled(), "an unproved domain lets the person go on")
  await picture("setup-2-domain")
  table["POST teams/acme/identity/domains/acme.test/verify"] = {
    refused: 409,
    code: "company_domain_record_missing",
    message: "The TXT record was not found yet. Check the name and the value; a new record can take a few minutes.",
  }
  await button(page, "Check record").click()
  await page.getByText("The TXT record was not found yet.").waitFor()
  const proved = { domains: [{ ...domain, state: "verified" }] }
  table["POST teams/acme/identity/domains/acme.test/verify"] = () => set(identity(proved))
  await button(page, "Check record").click()
  await button(page, "Continue").click()

  await page.getByText(`${origin}/login/team/acme/callback`).waitFor()
  expect((await page.getByText("Sign-out address").count()) === 0, "Okta gets a sign-out address, which it never uses")
  await picture("setup-3-settings")
  await page.getByLabel("Okta domain").fill("acme.okta.example.test")
  await page.getByLabel("Client ID").fill("0oa1b2c3d4e5f6g7h8i9")
  expect(await button(page, "Save and continue").isDisabled(), "it saves without a secret")
  await page.getByLabel("Client secret").fill("not-a-secret")
  table["PUT teams/acme/identity/oidc"] = () => set(identity({ ...proved, oidc_untested: provider() }))
  await button(page, "Save and continue").click()

  await page.getByText("Sign in once with your own work account.").waitFor()
  await picture("setup-4-test")
  table["POST teams/acme/identity/oidc/test"] = { url: "https://idp.example.test/authorize" }
  await button(page, "Test sign-in").click()
  await page.waitForURL(/idp\.example\.test/)
  same(sent, [
    ["POST teams/acme/identity/domains", { domain: "acme.test" }],
    ["POST teams/acme/identity/domains/acme.test/verify", null],
    ["POST teams/acme/identity/domains/acme.test/verify", null],
    [
      "PUT teams/acme/identity/oidc",
      {
        kind: "okta",
        address: "acme.okta.example.test",
        client_id: "0oa1b2c3d4e5f6g7h8i9",
        client_secret: "not-a-secret",
      },
    ],
    ["POST teams/acme/identity/oidc/test", null],
  ])

  set(identity(live))
  table["POST auth/teams/acme/callback"] = { state: "tested", team_id: "acme" }
  await visit(page, "/login/team/acme/callback?code=c&state=s")
  await page.getByText("Your team’s link.").waitFor()
  await picture("setup-5-done")
})
for (const [kind, title] of [
  ["microsoft", "At Microsoft Entra ID"],
  ["google", "At Google Workspace"],
  ["other", "At your provider"],
])
  await step(`the guide for ${kind}`, { "GET teams/acme/identity": identity({ domains: live.domains }) }, async (t) => {
    await visit(t.page, `/team/sign-in?team=acme&step=settings&provider=${kind}`)
    await t.page.getByRole("heading", { name: title }).waitFor()
    await t.picture(`setup-3-${kind}`)
  })
await step("SAML needs its add-on", { "GET teams/acme/identity": identity() }, async (t) => {
  await visit(t.page, "/team/sign-in?team=acme&provider=saml")
  await t.page.getByText("SAML needs the SAML add-on.").waitFor()
  await t.picture("setup-saml-addon")
})
await step("SAML with its add-on", { "GET teams/acme/identity": identity({}, { saml_addon: true }) }, async (t) => {
  await visit(t.page, "/team/sign-in?team=acme&provider=saml")
  await button(t.page, "Connect").waitFor()
  await t.picture("setup-saml")
})

const review = {
  refused: 409,
  code: "sso_review_required",
  message: "Review who loses access.",
  details: {
    members: [{ account_id: "acc_x", email: "ben@example.test" }],
    access: [
      { kind: "token", id: "tok_1", name: "ci-runner", account_id: "acc_x", email: "ben@example.test" },
      { kind: "agent", id: "consent_1", name: "claude-code", account_id: "acc_x", email: "ben@example.test" },
    ],
    digest: "digest-1",
  },
}
await step(
  "Require SSO shows who, which token and which agent",
  { "GET teams/acme/identity": identity(live) },
  async (t) => {
    const { page, table, sent } = t
    await visit(page, "/team?team=acme&tab=security")
    const require = page.getByRole("switch", { name: "Require SSO" })
    await require.waitFor()
    await t.picture("security")
    table["PUT teams/acme/identity/sso"] = (body) => (body.confirm ? identity({ ...live, required: true }) : review)
    await require.click()
    const dialog = page.getByRole("alertdialog")
    await dialog.getByText("API token ci-runner").waitFor()
    await dialog.getByText("AI agent Claude Code").waitFor()
    await t.picture("security-review")
    await dialog.getByRole("button", { name: "Require SSO" }).click()
    await page.locator('[role="switch"][aria-label="Require SSO"][aria-checked="true"]').waitFor()
    same(sent, [
      ["PUT teams/acme/identity/sso", { required: true }],
      ["PUT teams/acme/identity/sso", { required: true, confirm: "digest-1" }],
    ])
  },
)
const groups = [
  { id: "g1", name: "engineering@example.test", role: "member", members: 31 },
  { id: "g2", name: "platform@example.test", role: "admin", members: 4 },
  { id: "g3", name: "finance@example.test", role: "", members: 0 },
]
const none = identity(live).directory
const directoryOf = (over) => identity(live, { directory: { ...none, ...over } })
const scim = directoryOf({
  enabled: true,
  source: "scim",
  tokens: [{ id: "sct_1", created_at: "2026-12-01T09:00:00Z", last_used_at: "2026-12-30T09:00:00Z" }],
  users: 42,
  groups,
  synced_at: "2026-12-30T09:00:00Z",
})
const google = (held) =>
  directoryOf({
    enabled: true,
    source: "google",
    google: { client_email: "paperboat@company.iam.example.test", read_at: "2026-12-30T09:00:00Z", held },
    users: 212,
    groups,
    mapped_only: true,
    synced_at: "2026-12-30T09:00:00Z",
  })
const section = (page) => page.locator("#directory-sync").locator("..")
await step(
  "directory sync with a provider that sends",
  {
    "GET teams/acme/identity": identity(live),
    "POST teams/acme/identity/scim/tokens": {
      token: "pbscim_example",
      base_url: "https://api.example.test/scim/v2",
      status: scim,
    },
  },
  async ({ page, sent, picture }) => {
    await visit(page, "/team?team=acme&tab=security")
    await section(page).getByRole("button", { name: "Set up" }).click()
    const dialog = page.getByRole("dialog")
    await dialog.getByText("Your provider").waitFor()
    await picture("directory-setup")
    await dialog.getByRole("button", { name: "Continue" }).click()
    await dialog.getByText("pbscim_example").waitFor()
    await dialog.getByText("Push Groups").waitFor()
    await picture("directory-token")
    await dialog.getByText("I saved it").click()
    await dialog.getByRole("button", { name: "Done" }).click()
    await page.getByText("engineering@example.test").waitFor()
    await page.getByText("carol@other.test").waitFor()
    await picture("directory-scim")
    same(sent, [["POST teams/acme/identity/scim/tokens", null]])
  },
)
await step(
  "an admin who is not the owner gives no Admin role through a group",
  { "GET teams/acme/identity": { ...scim, can_map_admins: false } },
  async ({ page, picture }) => {
    await visit(page, "/team?team=acme&tab=security")
    await page.getByLabel("platform@example.test").waitFor()
    if (await page.getByLabel("platform@example.test").isEnabled())
      throw new Error("an admin can change the Admin group")
    if (await section(page).getByRole("button", { name: "New token" }).isEnabled())
      throw new Error("an admin can make a token while a group makes admins")
    await page.getByLabel("engineering@example.test").click()
    const option = page.getByRole("option", { name: "Admin (only the owner)" })
    await option.waitFor()
    if ((await option.getAttribute("aria-disabled")) !== "true") throw new Error("Admin can be chosen")
    await picture("directory-admin")
  },
)
await step(
  "the owner hears who else may have the token before a group makes admins",
  {
    "GET teams/acme/identity": { ...scim, directory: { ...scim.directory, others_made: ["Ben Ito"] } },
    "PUT teams/acme/identity/directory": scim,
  },
  async ({ page, sent, picture }) => {
    await visit(page, "/team?team=acme&tab=security")
    const choose = async (role) => {
      await page.getByLabel("engineering@example.test").click()
      await page.getByRole("option", { name: role, exact: true }).click()
    }
    const dialog = page.getByRole("alertdialog")
    await choose("Admin")
    await dialog.getByText("Ben Ito made the token in use").waitFor()
    await picture("directory-others-token")
    // A question with a long name in it is readable whole, and stays inside its box.
    const title = dialog.locator('[data-slot="alert-dialog-title"]')
    const whole = await title.evaluate((node) => {
      const [text, box] = [node.textContent, node.closest('[role="alertdialog"]').getBoundingClientRect()]
      node.textContent = `Delete ${"a-very-long-name".repeat(8)}’s variables?`
      const [now, height] = [node.getBoundingClientRect(), parseFloat(getComputedStyle(node).lineHeight)]
      const fits =
        now.left >= box.left &&
        now.right <= box.right &&
        node.scrollWidth <= node.clientWidth &&
        now.height > height * 1.5
      node.textContent = text
      return fits
    })
    same(whole, true)
    await dialog.getByRole("button", { name: "Create a new token" }).click()
    await page.getByRole("dialog").getByText("Your provider").waitFor()
    await page.getByRole("dialog").getByRole("button", { name: "Cancel" }).click()
    same(sent, [])
    await choose("Admin")
    await dialog.getByRole("button", { name: "Make admins" }).click()
    await dialog.waitFor({ state: "detached" })
    same(sent, [["PUT teams/acme/identity/directory", { group_roles: { g1: "admin" }, mapped_only: false }]])
  },
)
await step(
  "directory sync from Google, with removals that wait",
  {
    "GET teams/acme/identity": google(9),
    "PUT teams/acme/identity/directory": google(9),
    "POST teams/acme/identity/google/read": google(0),
  },
  async ({ page, sent, picture }) => {
    await visit(page, "/team?team=acme&tab=security")
    await section(page).getByRole("button", { name: "New key" }).click()
    await page.getByRole("dialog").getByText("Key file").waitFor()
    await picture("directory-google-key")
    await page.getByRole("dialog").getByRole("button", { name: "Cancel" }).click()
    await page.getByText("Choose a group").click()
    await page.getByRole("option", { name: "finance@example.test" }).click()
    await page.getByRole("button", { name: "Remove 9 people" }).waitFor()
    await picture("directory-google")
    await page.getByRole("button", { name: "Remove 9 people" }).click()
    await page.getByRole("alertdialog").getByRole("button", { name: "Remove" }).click()
    await page.getByRole("button", { name: "Remove 9 people" }).waitFor({ state: "detached" })
    same(sent, [
      ["PUT teams/acme/identity/directory", { group_roles: { g3: "member" }, mapped_only: true }],
      ["POST teams/acme/identity/google/read", { confirm: true }],
    ])
  },
)
await step(
  "a team that waits for the sign-in leads to its page",
  {
    "GET teams/acme/identity": {
      refused: 403,
      code: "team_sso_required",
      message: "This team needs your company sign-in.",
      details: { team_id: "acme" },
    },
    ...entrance("sign_in"),
  },
  async (t) => {
    await visit(t.page, "/team?team=acme&tab=security")
    await button(t.page, "Sign in").click()
    await t.page.waitForURL(/\/login\/team\/acme\?return_to=%2Fteam/)
  },
)
await step(
  "the person approves their token and their agent",
  {
    "POST workspaces/acme/api-tokens/tok_2/approve": { api_token: {} },
    "POST teams/acme/agents/consent_2/approve": { agent: {} },
  },
  async (t) => {
    await visit(t.page, "/access?tab=tokens")
    await button(t.page, "Approve backup-job").waitFor()
    const name = button(t.page, "backup-job")
    expect(await name.evaluate((el) => el.scrollWidth <= el.clientWidth), "the token's name is cut off beside Approve")
    await t.picture("tokens")
    await button(t.page, "Approve backup-job").click()
    await visit(t.page, "/access?tab=agents")
    const row = t.page.locator('[data-team-agent="cursor"]')
    await row.waitFor()
    await t.picture("agents")
    await row.getByRole("button").last().click()
    await t.page.getByRole("menuitem", { name: "Approve" }).click()
    await t.page.waitForTimeout(500)
    same(
      t.sent.map(([at]) => at),
      ["POST workspaces/acme/api-tokens/tok_2/approve", "POST teams/acme/agents/consent_2/approve"],
    )
  },
)
await step(
  "an agent of a SAML domain waits for its person",
  { "POST mcp-clients/agent_2/approve": { client: {} } },
  async (t) => {
    await visit(t.page, "/access?tab=agents")
    const row = t.page.locator('[data-agent="agent_2"]')
    await row.getByText("Needs approval").waitFor()
    await t.picture("agent-waits")
    await row.getByRole("button").last().click()
    await t.page.getByRole("menuitem", { name: "Approve" }).click()
    await t.page.waitForTimeout(500)
    same(
      t.sent.map(([at]) => at),
      ["POST mcp-clients/agent_2/approve"],
    )
  },
)
const visitOfLink = { team: "Acme", team_id: "acme", expires_at: new Date(Date.now() + 6 * 864e5).toISOString() }
const madeLink = { made_by: "Ana Kovač", expires_at: visitOfLink.expires_at, opened_at: null }
await step("an admin sends a setup link and cancels it", { "GET teams/acme/identity": identity() }, async (t) => {
  const { page, table } = t
  await visit(page, "/team?team=acme&tab=security")
  await button(page, "Send a setup link").click()
  await page.getByLabel("Email of your IT person").fill("it@acme.test")
  await t.picture("setup-link-new")
  const status = identity({}, { setup_link: madeLink })
  table["POST teams/acme/identity/setup-link"] = { url: `${origin}/setup#token=stub`, status }
  await button(page, "Create link").click()
  await page.getByText("Sent to it@acme.test.").waitFor()
  await t.picture("setup-link-made")
  await button(page, "Done").click()
  await page.getByText("Not yet").waitFor()
  await t.picture("setup-link")
  table["DELETE teams/acme/identity/setup-link"] = identity()
  await button(page, "Cancel link").click()
  await page.getByRole("alertdialog").getByRole("button", { name: "Cancel link" }).click()
  await page.getByText("Not yet").waitFor({ state: "detached" })
  same(t.sent, [
    ["POST teams/acme/identity/setup-link", { email: "it@acme.test" }],
    ["DELETE teams/acme/identity/setup-link", null],
  ])
})
await step(
  "the setup link's page, without an account",
  { "POST setup-link": visitOfLink, "GET setup-link": visitOfLink, "GET setup-link/identity": identity() },
  async (t) => {
    const { page, table } = t
    await page.context().clearCookies({ name: "pb-dev-session" })
    await visit(page, "/setup#token=stub")
    await page.getByRole("heading", { name: "Set up Acme" }).waitFor()
    expect(!page.url().includes("stub"), "the token stays in the address")
    same(t.sent, [["POST setup-link", { token: "stub" }]])
    expect(await button(page, "Finish").isDisabled(), "Finish works with nothing set up")
    await t.picture("setup-page")
    await button(page, "Set up").first().click()
    await button(page, "Choose Okta").waitFor()
    await t.picture("setup-page-1-provider")
    await button(page, "Choose Okta").click()
    await page.getByLabel("Domain", { exact: true }).waitFor()
    table["GET setup-link/identity"] = identity({ domains: [{ ...domain, state: "pending" }] })
    table["POST setup-link/identity/domains"] = table["GET setup-link/identity"]
    await page.getByLabel("Domain", { exact: true }).fill("acme.test")
    await button(page, "Add domain").click()
    await page.getByText(domain.record_value).waitFor()
    expect((await button(page, "Remove acme.test").count()) === 0, "the link offers to remove a domain")
    await t.picture("setup-page-2-domain")
    table["GET setup-link/identity"] = identity({ domains: live.domains })
    await visit(page, "/setup?link=open&provider=okta&step=settings")
    await page.getByLabel("Client secret").waitFor()
    await t.picture("setup-page-3-settings")
    table["GET setup-link/identity"] = identity({ domains: live.domains, oidc_untested: live.oidc })
    table["POST setup-link/identity/oidc/test"] = { url: "https://idp.example.test/authorize" }
    await visit(page, "/setup?link=open&provider=okta&step=test")
    await button(page, "Test sign-in").waitFor()
    await t.picture("setup-page-4-test")
    await button(page, "Test sign-in").click()
    await page.waitForURL(/idp\.example\.test/)
    table["GET setup-link/identity"] = identity(live)
    table["GET auth/teams/acme"] = {
      refused: 404,
      code: "company_sign_in_off",
      message: "This team has no company sign-in.",
    }
    table["POST auth/teams/acme/callback"] = { state: "tested", team_id: "acme" }
    await visit(page, "/login/team/acme/callback?code=c&state=s")
    await page.waitForURL(/\/setup\?link=open&step=done/)
    await button(page, "Done").waitFor()
    expect((await button(page, "Remove").count()) === 0, "the link offers to remove the sign-in")
    await t.picture("setup-page-5-done")
    await button(page, "Done").click()
    await button(page, "Finish").waitFor()
    await button(page, "Set up").click()
    await page.getByRole("dialog").waitFor()
    await t.picture("setup-page-6-directory")
    await page.getByRole("dialog").getByRole("button", { name: "Cancel" }).click()
    table["POST setup-link/finish"] = {}
    await button(page, "Finish").click()
    await page.getByRole("heading", { name: "You’re done" }).waitFor()
    await t.picture("setup-page-7-finished")
  },
)
await step(
  "a setup link that is over",
  {
    "POST setup-link": {
      refused: 410,
      code: "setup_link_ended",
      message: "This link has expired or was cancelled. Ask whoever sent it to you for a new one.",
    },
  },
  async (t) => {
    await t.page.context().clearCookies({ name: "pb-dev-session" })
    await visit(t.page, "/setup#token=old")
    await t.page.getByText("Ask whoever sent it to you").waitFor()
    await t.picture("setup-page-over")
  },
)
await step("the SAML add-on in Billing", {}, async (t) => {
  await visit(t.page, "/billing")
  await button(t.page, "Add SAML").click()
  await t.page.getByRole("alertdialog").getByText("Charged now").waitFor()
  await t.picture("billing-saml")
})

await browser.close()
process.exit(failed === 0 ? 0 : 1)
