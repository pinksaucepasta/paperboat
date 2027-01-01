// Pictures of the panel's pages against scripts/fixture.mts: dark and light, desktop and phone, full, one row and empty.
// usage: PW_MODULE=<playwright-core index.mjs> PW_CHROMIUM=<chromium> node scripts/shots.mjs [out dir] [name filter]
// The app must run on APP_PORT (default 3199) with ADMIN_PAPERBOAT_SERVER_URL and STATUS_API_URL at FIXTURE_PORT (3198).
import { mkdirSync } from "node:fs"
import { controls } from "../../console/scripts/text-centering.mjs"
import { emergencyRun, reference, startFixture } from "./fixture.mts"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = `http://127.0.0.1:${process.env.APP_PORT ?? 3199}`
const out = process.argv[2] ?? "shots"
const wanted = process.argv[3] ?? ""
const main = process.argv[1]?.endsWith("/shots.mjs") // tools/web-visual-diff.mjs takes the list and the fixture
if (main) mkdirSync(out, { recursive: true })
export const fixture = await startFixture(Number(process.env.FIXTURE_PORT ?? 3198))

const menu = (row) => async (p) => {
  await p.locator("tbody tr").nth(row).getByRole("button", { name: "Actions" }).click()
  await p.getByRole("menu").waitFor()
}
const choose = (row, item) => async (p) => {
  await menu(row)(p)
  await p.getByRole("menuitem", { name: item }).click()
  await p.getByRole("dialog").waitFor()
}
const press = (name) => async (p) => {
  await p.getByRole("button", { name, exact: true }).first().click()
  await p.getByRole("dialog").waitFor()
}
/** The GitHub section once the app is made. */
const withGitHubApp = async (p) => {
  const app = {
    source: "panel",
    name: "Paperboat Acme",
    url: "https://github.example.test/apps/paperboat-acme",
    people: 3,
    teams: 1,
  }
  await p.route("**/v1/admin/settings/github", (route) => route.fulfill({ json: { data: app } }), { times: 1 })
  await p.reload()
  await p.getByRole("link", { name: app.name }).waitFor()
}
const signIn = async (p, password) => {
  await p.getByLabel("Email").fill("root@example.test")
  await p.getByLabel("Password").fill(password)
  await p.getByRole("button", { name: "Sign in", exact: true }).click()
}
const invited = (token) => async (p) => {
  await p.getByLabel("Your name").fill("Nadia Brandt")
  await p.getByLabel("Choose a password").fill("a sufficiently long password")
  await p.getByRole("button", { name: "Set password and continue" }).click()
  await (token ? p.getByAltText("Code for your authenticator app") : p.getByText("This link does not work")).waitFor()
}
const invitation = (token) => `/login#invite=${token}&email=nadia%40example.test`
/** The next request to `path` fails. */
const failOnce = (p, path) =>
  p.route(
    `**/api/v1/operator/${path}`,
    (route) =>
      route.fulfill({
        status: 503,
        json: {
          error: {
            code: "operator_unavailable",
            message: "Operator authentication is unavailable.",
            support_reference: "support_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64",
          },
        },
      }),
    { times: 1 },
  )
const unanswered = async (p) => {
  await failOnce(p, "me")
  await p.reload()
  await p.getByRole("button", { name: "Retry" }).waitFor()
}
const noKey = async (p) => {
  await failOnce(p, "mfa/enroll")
  await p.getByLabel("Your name").fill("Nadia Brandt")
  await p.getByLabel("Choose a password").fill("a sufficiently long password")
  await p.getByRole("button", { name: "Set password and continue" }).click()
  await p.getByRole("button", { name: "Start again" }).waitFor()
}
const stuck = async (p) => {
  await toCode(p)
  await failOnce(p, "logout")
  await p.getByRole("button", { name: "Start again" }).click()
  await p.getByText("Couldn’t start again").waitFor()
}
const toForgot = async (p) => {
  await p.getByRole("button", { name: "Forgot password?" }).click()
  await p.getByRole("button", { name: "Send link" }).waitFor()
}
const toCode = async (p) => {
  await signIn(p, "correct horse battery")
  await p.getByLabel("6-digit code").waitFor()
}
const addTracker = async (p) => {
  await press("Add server")(p)
  await p.getByRole("checkbox", { name: "Error tracker" }).click()
  await p.getByText("Paperboat is away for a few seconds").waitFor()
}
const emergency = (change) => () => Object.assign(fixture.world("admin").emergency, change)

/** Name, path, what to do before the picture, what the fixture must be in first, and who looks when it is not the admin. */
export const pages = [
  ["overview", "/overview"],
  ["overview-support", "/overview", undefined, undefined, "support"],
  ["problems", "/overview?tab=problems"],
  [
    "problems-watched",
    "/overview?tab=problems",
    async (p) => {
      for (const s of await p.locator("[data-watched] > button").all()) await s.click()
    },
  ],
  ["problems-status", "/overview?tab=status"],
  ["users", "/users"],
  ["users-menu", "/users", menu(1)],
  ["user", "/users/usr_1000"],
  ["user-banned", "/users/usr_1003"],
  ["user-payment", "/users/usr_1001"],
  ["user-machines", "/users/usr_1000?tab=machines"],
  ["user-tunnels", "/users/usr_1000?tab=tunnels"],
  ["user-signins", "/users/usr_1000?tab=sign-ins"],
  ["user-ban", "/users", choose(0, "Ban")],
  ["teams", "/teams"],
  ["team", "/teams/team_200"],
  ["team-members", "/teams/team_200?tab=members"],
  ["errors", "/errors"],
  ["errors-tracker", "/errors?tab=tracker"],
  ["errors-slow", "/errors?tab=slow"],
  ["errors-logs", "/errors?tab=logs"],
  ["error", `/errors/${reference("err")}`],
  [
    "error-all-frames",
    `/errors/${reference("err")}`,
    async (p) => {
      await p.getByRole("button", { name: "Show all 9" }).click()
      await p.getByRole("region", { name: "Stack" }).scrollIntoViewIfNeeded()
    },
  ],
  [
    "error-details",
    "/errors/tracker/paperboat-server/9100",
    async (p) => {
      await p.getByRole("button", { name: "Technical details" }).click()
      await p.getByText("Error type").scrollIntoViewIfNeeded()
    },
  ],
  ["error-tracker-down", `/errors/${reference("down")}`],
  ["error-issue", "/errors/tracker/paperboat-server/9100"],
  ["error-issue-down", "/errors/tracker/paperboat-server/9199"],
  ["error-bundle", `/errors/${reference("bundle")}`],
  ["machines", "/machines"],
  ["machine", "/machines/host_303"],
  ["abuse", "/abuse"],
  [
    "abuse-report",
    "/abuse",
    async (p) => {
      await p.locator("tbody tr").first().click()
      await p.getByRole("dialog").waitFor()
    },
  ],
  ["abuse-blocked", "/abuse?tab=blocked"],
  ["abuse-block", "/abuse?tab=blocked", press("Block")],
  ["regions", "/regions"],
  ["region", "/regions/eu"],
  ["region-menu", "/regions/eu", menu(0)],
  [
    "region-add-server",
    "/regions/eu",
    async (p) => {
      await press("Add node")(p)
      await p.getByRole("dialog").locator("[data-protocol]").first().waitFor()
    },
  ],
  ["region-remove-server", "/regions/eu", choose(1, "Remove node")],
  ["releases", "/releases"],
  ["announcements", "/announcements"],
  ["announcements-new", "/announcements", press("New announcement")],
  ["analytics", "/analytics"],
  ["analytics-console", "/analytics?tab=console"],
  ["audit", "/audit"],
  [
    "audit-event",
    "/audit",
    async (p) => {
      await p.locator("tbody tr").first().click()
      await p.getByRole("dialog").waitFor()
    },
  ],
  ["settings", "/settings"],
  ["settings-domains", "/settings?tab=domains"],
  ["settings-plans", "/settings?tab=plans"],
  [
    "settings-plan-pro",
    "/settings?tab=plans",
    async (p) => {
      await p.getByRole("button", { name: "Pro", exact: true }).click()
      await p.getByRole("dialog").getByLabel("Tunnels", { exact: true }).fill("20")
      await p.getByText("36 customers use more now.").waitFor()
    },
  ],
  [
    "settings-plan-team",
    "/settings?tab=plans",
    async (p) => {
      await p.getByRole("button", { name: "Team", exact: true }).click()
      await p.getByRole("dialog").waitFor()
    },
  ],
  ["settings-me", "/settings?tab=me"],
  ["settings-code-new", "/settings?tab=me", press("Make new codes")],
  ["settings-code-replace", "/settings?tab=me", press("Replace")],
  [
    "settings-code-setup",
    "/settings?tab=me",
    async (p) => {
      await press("Replace")(p)
      await p.getByLabel("6-digit code of the present one").fill("123456")
      await p.getByText("Set up the new authenticator").waitFor()
    },
  ],
  ["emergency-code", "/settings?tab=emergency", press("Replace the keys"), emergency({ ready: true, run: undefined })],
  ["emergency-before", "/settings?tab=emergency", undefined, emergency({ ready: false, run: undefined })],
  ["emergency-start", "/settings?tab=emergency", undefined, emergency({ ready: true, run: undefined })],
  ["emergency-running", "/settings?tab=emergency", undefined, emergency({ ready: true, run: emergencyRun("pickup") })],
  ["emergency-after", "/settings?tab=emergency", undefined, emergency({ ready: true, run: emergencyRun("done") })],
  // A server with its own accounts (scripts/selfhost-fixture.mts).
  ...[
    ["selfhost-overview", "/overview"],
    [
      "selfhost-bell",
      "/overview",
      async (p) => {
        await p.getByRole("button", { name: /^Problems/ }).click()
        await p.getByText("Version 2027.01.06 is available").waitFor()
      },
    ],
    ["selfhost-add-tracker", "/servers", addTracker],
    [
      "selfhost-add-tracker-command",
      "/servers",
      async (p) => {
        await addTracker(p)
        await p.getByRole("button", { name: "Get install command" }).click()
        await p.getByText("Run this command on the new server").waitFor()
      },
    ],
    ["selfhost-users", "/users"],
    ["selfhost-users-invited", "/users?state=invited"],
    ["selfhost-users-invited-new-link", "/users?state=invited", choose(0, "New link")],
    ["selfhost-users-invited-revoke", "/users?state=invited", choose(0, "Revoke")],
    ["selfhost-users-waiting", "/users?state=waiting"],
    ["selfhost-users-waiting-menu", "/users?state=waiting", menu(0)],
    ["selfhost-users-approve", "/users?state=waiting", choose(0, "Approve")],
    ["selfhost-users-decline", "/users?state=waiting", choose(0, "Decline")],
    ["selfhost-users-decline-waiting", "/users?state=waiting", press("Decline all")],
    ["selfhost-invite", "/users", press("Invite person")],
    [
      "selfhost-invite-link",
      "/users",
      async (p) => {
        await press("Invite person")(p)
        await p.getByLabel("Email").fill("sam.with.a.long.address@engineering.example.test")
        await p.getByRole("button", { name: "Invite", exact: true }).click()
        await p.locator("[data-secret]").waitFor()
      },
    ],
    ["selfhost-teams-new", "/teams", press("Create team")],
    ["selfhost-updates", "/settings?tab=updates"],
    ["selfhost-update-dialog", "/settings?tab=updates", press("Update to 2027.01.06")],
    ["selfhost-servers", "/servers"],
    [
      "selfhost-server",
      "/servers",
      async (p) => {
        await p.getByRole("button", { name: "box-1" }).click()
        await p.getByRole("dialog").waitFor()
      },
    ],
    ["selfhost-server-add", "/servers", press("Add server")],
    ["selfhost-sign-in", "/settings?tab=sign-in"],
    [
      "selfhost-join-rules",
      "/settings?tab=sign-in",
      async (p) => {
        await p.getByRole("button", { name: "Change", exact: true }).first().click()
        await p.getByRole("dialog").waitFor()
      },
    ],
    [
      "selfhost-join-automatic",
      "/settings?tab=sign-in",
      async (p) => {
        await p.getByRole("button", { name: "Change", exact: true }).first().click()
        await p.getByRole("dialog").getByLabel("Approval").click()
        await p.getByRole("menuitemradio", { name: "Automatic" }).click()
        await p.getByText("Approve the 2 waiting now too").waitFor()
      },
    ],
    ["selfhost-provider", "/settings?tab=sign-in", press("Add provider")],
    [
      "selfhost-passwords-off",
      "/settings?tab=sign-in",
      async (p) => {
        await p.getByRole("switch", { name: "Sign in with a password" }).click()
        await p.getByRole("link", { name: "Show them" }).waitFor()
      },
    ],
    ["selfhost-github", "/settings?tab=github"],
    ["selfhost-github-app", "/settings?tab=github", withGitHubApp],
    [
      "selfhost-github-remove",
      "/settings?tab=github",
      async (p) => {
        await withGitHubApp(p)
        await press("Remove")(p)
      },
    ],
    ["selfhost-server", "/settings?tab=server"],
    [
      "selfhost-mail",
      "/settings?tab=server",
      async (p) => {
        await p.getByRole("button", { name: "Mail server actions" }).click()
        await p.getByRole("menuitem", { name: "Change" }).click()
        await p.getByRole("dialog").waitFor()
      },
    ],
  ].map(([name, path, act]) => [name, path, act, undefined, "admin-selfhost"]),
  ["admin-login", "/login", undefined, undefined, "nobody"],
  [
    "admin-login-password-wrong",
    "/login",
    async (p) => {
      await signIn(p, "wrong")
      await p.getByRole("alert").waitFor()
    },
    undefined,
    "nobody",
  ],
  ["admin-login-invited", invitation("invite-FIXTURE-token"), undefined, undefined, "nobody"],
  ["admin-login-invited-used", invitation("used"), invited(false), undefined, "nobody"],
  ["admin-login-enroll", invitation("invite-FIXTURE-token"), invited(true), undefined, "nobody"],
  [
    "admin-login-recovery-codes",
    invitation("invite-FIXTURE-token"),
    async (p) => {
      await invited(true)(p)
      await p.getByLabel("6-digit code").fill("123456")
      await p.getByRole("button", { name: "I saved them" }).waitFor()
    },
    undefined,
    "nobody",
  ],
  ["admin-login-unanswered", "/login", unanswered, undefined, "nobody"],
  ["admin-login-no-key", invitation("invite-FIXTURE-token"), noKey, undefined, "nobody"],
  ["admin-login-stuck", "/login", stuck, undefined, "nobody"],
  ["selfhost-login", "/login", undefined, undefined, "nobody-selfhost"],
  ["selfhost-login-unanswered", "/login", unanswered, undefined, "nobody-selfhost"],
  ["selfhost-login-invited", invitation("invite-FIXTURE-token"), undefined, undefined, "nobody-selfhost"],
  ["selfhost-login-invited-used", invitation("used"), invited(false), undefined, "nobody-selfhost"],
  ["selfhost-login-enroll", invitation("invite-FIXTURE-token"), invited(true), undefined, "nobody-selfhost"],
  ["selfhost-login-no-key", invitation("invite-FIXTURE-token"), noKey, undefined, "nobody-selfhost"],
  ["selfhost-login-stuck", "/login", stuck, undefined, "nobody-selfhost"],
  ["selfhost-login-code", "/login", toCode, undefined, "nobody-selfhost"],
  ["selfhost-login-forgot", "/login", toForgot, undefined, "nobody-selfhost"],
  [
    "selfhost-login-forgot-sent",
    "/login",
    async (p) => {
      await toForgot(p)
      await p.getByLabel("Email").fill("root@example.test")
      await p.getByRole("button", { name: "Send link" }).click()
      await p.getByText("a link is on its way").waitFor()
    },
    undefined,
    "nobody-selfhost",
  ],
  ["selfhost-provider-refused", "/login/provider/company?error=access_denied", undefined, undefined, "nobody-selfhost"],
  ["selfhost-link-missing", "/link", undefined, undefined, "nobody-selfhost"],
  ["admin-login-code", "/login", toCode, undefined, "nobody"],
  [
    "admin-login-half",
    "/login",
    async (p) => {
      await toCode(p)
      await p.addStyleTag({ content: ".animate-caret-blink { animation: none !important }" })
      await p.getByLabel("6-digit code").fill("123")
    },
    undefined,
    "nobody",
  ],
  [
    "admin-login-full",
    "/login",
    async (p) => {
      await p.route("**/mfa/verify", () => {})
      await toCode(p)
      await p.getByLabel("6-digit code").fill("123456")
    },
    undefined,
    "nobody",
  ],
  [
    "admin-login-wrong",
    "/login",
    async (p) => {
      await p.unroute("**/mfa/verify")
      await toCode(p)
      await p.getByLabel("6-digit code").fill("000000")
      await p.getByRole("alert").waitFor()
    },
    undefined,
    "nobody",
  ],
  [
    "admin-login-recovery",
    "/login",
    async (p) => {
      await toCode(p)
      await p.getByRole("button", { name: "Use a recovery code" }).click()
      await p.getByLabel("Recovery code").waitFor()
    },
    undefined,
    "nobody",
  ],
  ["selfhost-link", "/link#token=fixture", undefined, undefined, "nobody-selfhost"],
]
const looks = [
  ["desk-dark", { viewport: { width: 1440, height: 1000 }, colorScheme: "dark" }],
  ["desk-light", { viewport: { width: 1440, height: 1000 }, colorScheme: "light" }],
  ["phone-dark", { viewport: { width: 390, height: 844 }, colorScheme: "dark" }],
  ["phone-light", { viewport: { width: 390, height: 844 }, colorScheme: "light" }],
]
const sizes = { "": "admin", "none-": "admin-none", "one-": "admin-one" }

if (main) {
  const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
  let bad = 0
  for (const [look, options] of looks) {
    for (const [prefix, session] of Object.entries(sizes)) {
      // The empty and one-row lists are looked at once, in the first look.
      if (prefix && look !== "desk-dark") continue
      const context = await browser.newContext({ ...options, reducedMotion: "reduce" }) // the boat in the logo stands still
      // The status service knows no session: the empty panel has no problems either.
      const { problems, fixed } = fixture.world("admin")
      if (prefix === "none-") Object.assign(fixture.world("admin"), { problems: [], fixed: [] })
      const signIn = (value) =>
        context.addCookies([
          { name: "pb-operator-session", value, url: origin },
          { name: "pb-admin-csrf", value: "csrf-fixture", url: origin },
        ])
      const page = await context.newPage()
      let name = ""
      const note = (text) => {
        bad++
        console.log(name, text)
      }
      page.on("pageerror", (e) => note(`page error: ${e.message.slice(0, 200)}`))
      page.on("console", (m) => {
        if (m.type() === "error" && !/Failed to load resource/.test(m.text()))
          note(`console: ${m.text().slice(0, 300)}`)
      })
      for (const [title, path, act, before, as] of pages) {
        name = `${prefix}${title}-${look}`
        if (
          !name.includes(wanted) ||
          (prefix && (act || as || path.split("/").length > 2 || title.startsWith("emergency")))
        )
          continue
        before?.()
        fixture.pending.clear() // a picture of the login leaves its sign-in half done
        await signIn(as ?? session)
        await page.goto(origin + path)
        await page.locator("main main, h1").first().waitFor()
        await page
          .waitForFunction(
            () => !document.querySelector('[data-state="loading"], main [data-slot="skeleton"]'),
            undefined,
            { timeout: 15000 },
          )
          .catch(() => note("still loading"))
        try {
          await act?.(page)
        } catch (e) {
          note(`step failed: ${String(e.message).split("\n")[0]}`)
        }
        await page.waitForTimeout(350)
        const wide = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)
        if (wide > 0) note(`is ${wide}px wider than the window`)
        for (const what of await page.evaluate(controls)) note(`not 32 px on one line: ${what}`)
        await page.screenshot({ path: `${out}/${name}.png`, fullPage: !act })
      }
      await context.close()
      Object.assign(fixture.world("admin"), { problems, fixed })
    }
  }
  await browser.close()
  fixture.close()
  console.log(bad === 0 ? "no errors" : `${bad} problems`)
  process.exit(bad ? 1 : 0)
}
