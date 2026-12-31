// Pictures of the console's pages on a server with its own accounts, against scripts/pages-stub.mjs: desktop and phone,
// light and dark. The app must run at ORIGIN against the stub (which this script does not start).
// usage: PW_MODULE=<playwright-core index.mjs> PW_CHROMIUM=<chromium> ORIGIN=http://127.0.0.1:3171 node scripts/shots-selfhost.mjs [out] [filter]
import { mkdirSync } from "node:fs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const out = process.argv[2] ?? "shots"
const wanted = process.argv[3] ?? ""
const main = process.argv[1]?.endsWith("/shots-selfhost.mjs") // tools/web-visual-diff.mjs takes only the list
if (main) mkdirSync(out, { recursive: true })

const press = (name) => async (p) => {
  await p.getByRole("button", { name, exact: true }).first().click()
}
const signIn = (email) => async (p) => {
  await p.getByLabel("Email").fill(email)
  await p.getByLabel("Password").fill("a sufficiently long password")
  await p.getByRole("button", { name: "Sign in", exact: true }).click()
}
const inDialog = (name) => async (p) => {
  await press(name)(p)
  await p.getByRole("dialog").waitFor()
}
const all =
  (...steps) =>
  async (p) => {
    for (const step of steps) await step(p)
  }

const linkOf = (name) => (p) => p.getByRole("dialog", { name }).getByRole("button", { name: "Done" }).waitFor()
/** Name, path, what to do before the picture, whether nobody is signed in, the workspace, and the stub (a server without mail). */
export const pages = [
  ["login", "/login", undefined, true],
  ["login-signup", "/login", press("Create account"), true],
  ["login-forgot", "/login", press("Forgot password?"), true],
  [
    "login-forgot-sent",
    "/login",
    all(press("Forgot password?"), async (p) => {
      await p.getByLabel("Email").fill("lisa@example.test")
      await press("Send link")(p)
      await p.getByText("a link is on its way").waitFor()
    }),
    true,
  ],
  [
    "login-confirm-email",
    "/login",
    all(signIn("confirm@example.test"), (p) => p.getByRole("heading", { name: "Check your email" }).waitFor()),
    true,
  ],
  [
    "login-waiting",
    "/login",
    all(signIn("waiting@example.test"), (p) => p.getByText("You get an email then").waitFor()),
    true,
  ],
  ["login-failed", "/login/failed?ref=support_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64", undefined, true],
  ["link-reset", "/link#token=reset", (p) => p.getByRole("heading", { name: "Choose a new password" }).waitFor(), true],
  [
    "link-confirm",
    "/link#token=confirm",
    (p) => p.getByRole("heading", { name: "Confirm your email" }).waitFor(),
    true,
  ],
  ["link-missing", "/link", undefined, true],
  [
    "login-second-factor",
    "/login",
    all(signIn("factor@example.test"), (p) => p.getByRole("heading", { name: "Second factor" }).waitFor()),
    true,
  ],
  [
    "login-code-half",
    "/login",
    all(signIn("factor@example.test"), async (p) => {
      await p.addStyleTag({ content: ".animate-caret-blink { animation: none !important }" })
      await p.getByLabel("6-digit code").fill("123")
    }),
    true,
  ],
  [
    "login-code-full",
    "/login",
    all(
      (p) => p.route("**/second-factor/verify", () => {}),
      signIn("factor@example.test"),
      (p) => p.getByLabel("6-digit code").fill("123456"),
    ),
    true,
  ],
  [
    "login-setup-half",
    "/login",
    all(signIn("setup@example.test"), (p) => p.getByLabel("6-digit code").fill("4082")),
    true,
  ],
  [
    "login-wrong-code",
    "/login",
    all(signIn("factor@example.test"), async (p) => {
      await p.getByLabel("6-digit code").fill("000000")
      await p.getByText("Wrong code").waitFor()
      await p.waitForFunction(
        () => document.activeElement?.autocomplete === "one-time-code" && document.activeElement.value === "",
      )
    }),
    true,
  ],
  [
    "login-recovery-code",
    "/login",
    all(signIn("factor@example.test"), press("Use a recovery code"), (p) => p.getByLabel("Recovery code").waitFor()),
    true,
  ],
  [
    "login-factor-setup",
    "/login",
    all(signIn("setup@example.test"), (p) => p.getByAltText("Code for your authenticator app").waitFor()),
    true,
  ],
  [
    "login-no-key",
    "/login",
    all(
      (p) =>
        p.route(
          "**/second-factor/setup",
          (route) => route.fulfill({ status: 503, json: { error: { code: "unavailable", message: "Unavailable." } } }),
          { times: 1 },
        ),
      signIn("setup@example.test"),
      (p) => p.getByRole("button", { name: "Start again" }).waitFor(),
    ),
    true,
  ],
  [
    "login-recovery-codes",
    "/login",
    all(signIn("setup@example.test"), async (p) => {
      await p.getByLabel("6-digit code").fill("123456")
      await p.getByRole("button", { name: "I saved them" }).waitFor()
    }),
    true,
  ],
  ["link-invitation", "/link#token=fixture", (p) => p.getByRole("heading", { name: "Join Acme" }).waitFor(), true],
  ["provider-refused", "/login/provider/company?error=access_denied", undefined, true],
  [
    "agent-authorize",
    "/agents/authorize?request=req_1",
    async (p) => {
      await p.getByRole("heading", { name: "Connect Claude Code?" }).waitFor()
      await p.getByRole("checkbox", { name: /^Tunnels/ }).click()
    },
  ],
  [
    "agent-authorize-site",
    "/agents/authorize?request=req_2",
    (p) => p.getByText("Returns to claude.example.test").waitFor(),
  ],
  [
    "agent-authorize-closed",
    "/agents/authorize",
    (p) => p.getByRole("heading", { name: "This request is closed" }).waitFor(),
  ],
  ["machine-page", "/machines/m1"],
  [
    "tunnel-visibility",
    "/tunnels",
    async (p) => {
      await inDialog("New tunnel")(p)
      await p.getByRole("dialog").locator("[aria-haspopup]").last().click()
    },
  ],
  [
    "recordings-personal",
    "/terminals",
    async (p) => {
      await p
        .getByRole("button", { name: /^Recordings/ })
        .or(p.getByRole("tab", { name: /^Recordings/ }))
        .first()
        .click()
    },
  ],
  ["config-sync", "/config"],
  ["config-add-repository", "/config", inDialog("Connect a repository")],
  ["config-github-none", "/config", undefined, false, "personal", "selfhost-nogithub"],
  ["config-github-token", "/config", inDialog("Connect account"), false, "personal", "selfhost-nogithub"],
  [
    "config-github-classic",
    "/config",
    all(inDialog("Reconnect"), async (p) => {
      await p.getByLabel("Access token").fill("ghp_classic")
      await p.getByRole("button", { name: "Connect", exact: true }).click()
      await p.getByRole("alert").waitFor()
    }),
  ],
  ["config-new-app", "/config", undefined, false, "personal", "selfhost-newapp"],
  ["config-team-new-app", "/config", undefined, false, "acme", "selfhost-newapp"],
  ["config-team-back", "/github/callback?code=ok&state=s", undefined, false, "acme", "selfhost-newapp"],
  ["config-team-back-refused", "/github/callback?code=invisible&state=s", undefined, false, "acme", "selfhost-newapp"],
  [
    "config-team-remove",
    "/config",
    async (p) => {
      await p.getByRole("button", { name: "Actions for acme/dotfiles" }).click()
      await p.getByRole("menuitem", { name: "Remove" }).click()
      await p.getByRole("alertdialog").waitFor()
    },
    false,
    "acme",
  ],
  [
    "config-member-remove",
    "/team",
    async (p) => {
      await p
        .getByRole("button", { name: /^Actions for / })
        .last()
        .click()
      await p.getByRole("menuitem", { name: "Remove from team" }).click()
      await p.getByRole("alertdialog").getByText("has the key to").waitFor()
    },
    false,
    "acme",
  ],
  ["config-team-token", "/config", undefined, false, "acme"],
  ["config-team-token-new", "/config", inDialog("Connect a repository"), false, "acme"],
  [
    "config-team-token-writes",
    "/config",
    all(inDialog("Paste a new token"), async (p) => {
      await p.getByLabel("Access token").fill("github_pat_writes")
      await p.getByRole("button", { name: "Connect", exact: true }).click()
      await p.getByRole("alert").waitFor()
    }),
    false,
    "acme",
  ],
  ["config-github-pb", "/github/connect?link=link_1#fixture", inDialog("Approve")],
  ["account", "/account"],
  [
    "account-password",
    "/account",
    async (p) => {
      await p.locator("#sign-in").locator("..").getByRole("button", { name: "Change" }).click()
      await p.getByRole("dialog").waitFor()
    },
  ],
  ["account-turn-off", "/account", inDialog("Turn off")],
  ["account-setup", "/account", inDialog("Set up"), false, "personal", "selfhost-nofactor"],
  ["account-new-codes", "/account", inDialog("New codes")],
  ["overview", "/", (p) => p.locator("[data-paperboat-card]").waitFor()],
  ["usage", "/usage"],
  ["team", "/team", undefined, false, "acme"],
  [
    "invite-links",
    "/team",
    all(inDialog("Invite members"), async (p) => {
      await p.getByLabel("Email addresses").fill("ana@example.test, sam.with.a.long.address@engineering.example.test")
      await press("Create 2 invitations")(p)
      await linkOf("Invitation links")(p)
    }),
    false,
    "acme",
    "selfhost-nomail",
  ],
  [
    "invite-list",
    "/team",
    async (p) => {
      await p
        .getByRole("tab", { name: /^Invitations/ })
        .or(p.getByRole("button", { name: /^Invitations/ }))
        .first()
        .click()
      await p.getByRole("button", { name: "New link" }).first().waitFor()
    },
    false,
    "acme",
    "selfhost-nomail",
  ],
  [
    "invite-new-link",
    "/team",
    async (p) => {
      await p
        .getByRole("tab", { name: /^Invitations/ })
        .or(p.getByRole("button", { name: /^Invitations/ }))
        .first()
        .click()
      await press("New link")(p)
      await linkOf("Invitation link")(p)
    },
    false,
    "acme",
    "selfhost-nomail",
  ],
  ["team-storage", "/team?team=acme&tab=storage", undefined, false, "acme"],
  ["team-create", "/team", inDialog("Create team")],
  ["billing-gone", "/billing"],
  ["network-regions", "/network/regions", (p) => p.getByText("Europe").first().waitFor()],
  ["node-add", "/network/regions/eu", inDialog("Add node")],
  [
    "node-code",
    "/network/regions/eu",
    all(inDialog("Add node"), press("Enter the code"), async (p) => {
      await p.locator("#share-code").fill("Q4M2-7KXA")
    }),
  ],
  [
    "node-panel",
    "/network/regions/eu",
    async (p) => {
      await p.getByText("Frankfurt 1").first().click()
      await p.getByRole("button", { name: "Add to another account" }).waitFor()
    },
  ],
  [
    "node-share-code",
    "/network/regions/eu",
    async (p) => {
      await p.getByText("Frankfurt 1").first().click()
      await press("Add to another account")(p)
      await p.getByText("Code for one account").waitFor()
    },
  ],
]
const looks = [
  ["desk-dark", { viewport: { width: 1440, height: 1000 }, colorScheme: "dark" }],
  ["desk-light", { viewport: { width: 1440, height: 1000 }, colorScheme: "light" }],
  ["phone-dark", { viewport: { width: 390, height: 844 }, colorScheme: "dark" }],
  ["phone-light", { viewport: { width: 390, height: 844 }, colorScheme: "light" }],
]

if (main) {
  const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
  let bad = 0
  for (const [look, options] of looks) {
    for (const [title, path, act, signedOut, workspace, stub = "selfhost"] of pages) {
      const name = `${title}-${look}`
      if (!name.includes(wanted)) continue
      const context = await browser.newContext({ ...options, reducedMotion: "reduce", timezoneId: process.env.TZ })
      context.setDefaultTimeout(15_000)
      const cookies = [
        { name: "pb-stub", value: stub, url: origin },
        ...(signedOut
          ? []
          : [
              { name: "pb-dev-session", value: "rows", url: origin },
              { name: "pb-workspace", value: workspace ?? "personal", url: origin },
            ]),
      ]
      await context.addCookies(cookies)
      const page = await context.newPage()
      const note = (text) => {
        bad++
        console.log(name, text)
      }
      page.on("pageerror", (e) => note(`page error: ${e.message.slice(0, 200)}`))
      page.on("console", (m) => {
        if (m.type() === "error" && !/Failed to load resource/.test(m.text()))
          note(`console: ${m.text().slice(0, 300)}`)
      })
      try {
        await page.goto(origin + path)
        await page.waitForLoadState("networkidle").catch(() => {})
        // With data, not placeholders.
        const loaded = () =>
          page
            .waitForFunction(
              () => !document.querySelector('[data-slot="skeleton"], [data-state="loading"]'),
              undefined,
              {
                timeout: 30_000,
              },
            )
            .catch(() => note("still loading"))
        await loaded()
        await act?.(page)
        if (act) await loaded()
      } catch (e) {
        note(`step failed: ${String(e.message).split("\n")[0]}`)
      }
      await page.waitForTimeout(500)
      const wide = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)
      if (wide > 0) note(`is ${wide}px wider than the window`)
      if (
        await page.evaluate(() =>
          [...document.querySelectorAll("[data-mfa-enroll] button span")].some((el) => el.scrollWidth > el.clientWidth),
        )
      )
        note("the authenticator's key is cut")
      await page.screenshot({ path: `${out}/${name}.png`, fullPage: !act })
      await context.close()
    }
  }
  await browser.close()
  console.log(bad === 0 ? "no errors" : `${bad} problems`)
}
