// Photographs console and admin at two commits against the same stubs and counts the pixels that differ, page by page.
// Only tools/ci-job.sh's `visual` job runs it (never a shared machine):  tools/circle-test.sh visual -run <before>..<after>
//   node tools/web-visual-diff.mjs BEFORE_DIR AFTER_DIR OUT     both trees built; PW_MODULE, PW_CHROMIUM, PNG_MODULE; ONLY=<pattern of page names>
// The pages are those of admin/scripts/shots.mjs and console/scripts/shots-selfhost.mjs, plus the console's lists below. BEFORE is
// photographed twice: a pixel counts only when AFTER differs from both, so what moves by itself is reported apart ("noise").
// tools/web-loading.mjs takes the lists and the console's stub from here.
// OUT/summary.md is the table; OUT/visual.tgz holds before | after | differing pixels of every page.
import { execFileSync, spawn } from "node:child_process";
import { createServer } from "node:http";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";

const self = new URL(import.meta.url).pathname;
const looks = ["light-1280", "dark-1280", "light-360", "dark-360"];
const wideTitles = [
  "logs-network",
  "service-panel",
  "service-panel-tunnel",
  "service-new-tunnel",
  "tunnel-add-hostname",
  "tunnel-add-hostname-path",
  "billing",
  "tunnel-ended-lasting",
  "tunnel-ended-temporary",
  "tunnels-ended-menu-lasting",
  "tunnels-ended-menu-temporary",
];
const extraNetworkLooks = ["light-1024", "dark-1024", "light-1440", "dark-1440", "light-390", "dark-390"];
const tabletTitles = ["terminals", "terminal-tabs", "terminal-tabs-end"];
const tabletLooks = ["light-768", "dark-768"];
const takes = ["before", "again", "after"];

async function compare(before, after, out) {
  mkdirSync(join(out, "pages"), { recursive: true });
  const now = String(Date.now());
  const only = process.env.ONLY ? new RegExp(process.env.ONLY) : undefined;
  const activeLooks =
    only && extraNetworkLooks.some((look) =>
      wideTitles.some((title) => only.test(`console-${title}-${look}`)),
    )
      ? [...looks, ...extraNetworkLooks]
      : [...looks];
  if (only && tabletLooks.some((look) => tabletTitles.some((title) => only.test(`console-${title}-${look}`))))
    activeLooks.push(...tabletLooks);
  const jobs = activeLooks.flatMap((look) => takes.map((take) => ({ look, take })));
  const failed = [];
  // Two looks at a time: the three takes of a look run side by side, under the same load.
  const run = ({ look, take }, slot) =>
    new Promise((done) => {
      const port = 4300 + slot * 10;
      const child = spawn(
        "node",
        [
          self,
          "shoot",
          take === "after" ? after : before,
          look,
          join(out, "raw", take),
          `${port}`,
        ],
        {
          env: {
            ...process.env,
            NOW: now,
            FIXTURE_PORT: `${port + 1}`,
            TZ: "UTC",
          },
          stdio: "inherit",
        },
      );
      child.on("exit", (code) => {
        if (code) failed.push(`${take} ${look}`);
        done();
      });
    });
  for (let i = 0; i < jobs.length; i += 6)
    await Promise.all(jobs.slice(i, i + 6).map(run));

  const { PNG } = (await import(process.env.PNG_MODULE)).default;
  const shots = Object.fromEntries(
    takes.map((take) => [
      take,
      Object.assign(
        {},
        ...activeLooks.map((look) =>
          JSON.parse(
            readFileSync(join(out, "raw", take, `${look}.json`), "utf8"),
          ),
        ),
      ),
    ]),
  );
  const rows = [];
  for (const name of Object.keys(shots.before)) {
    const [a, b, c] = takes.map((take) => {
      try {
        return PNG.sync.read(
          readFileSync(join(out, "raw", take, `${name}.png`)),
        );
      } catch {
        return undefined;
      }
    });
    const notes = [
      ...new Set(
        takes.flatMap((take) =>
          (shots[take][name] ?? ["not photographed"]).map(
            (note) => `${take}: ${note}`,
          ),
        ),
      ),
    ];
    if (!a || !b || !c) {
      rows.push({ name, moved: Infinity, noise: 0, box: "", notes });
      continue;
    }
    const { moved, noise, box, picture } = difference(PNG, a, b, c);
    writeFileSync(join(out, "pages", `${name}.png`), PNG.sync.write(picture));
    if (a.height !== c.height) notes.push(`height ${a.height} → ${c.height}`);
    rows.push({ name, moved, noise, box, notes });
  }
  rows.sort(
    (one, two) =>
      two.moved - one.moved ||
      two.noise - one.noise ||
      one.name.localeCompare(two.name),
  );
  const same = rows.filter((row) => !row.moved);
  const table = [
    `${rows.length} pictures of ${new Set(rows.map((row) => row.name.replace(/-(light|dark)-\d+$/, ""))).size} pages, ${rows.length - same.length} differ, ${same.length} are the same to the pixel.`,
    ...(failed.length ? [`Runs that broke: ${failed.join(", ")}`] : []),
    "",
    "| page | pixels moved | where (x,y–x,y) | noise | notes |",
    "|---|---|---|---|---|",
    ...rows.map(
      (row) =>
        `| ${row.name} | ${row.moved} | ${row.box} | ${row.noise} | ${row.notes.join("; ").replaceAll("|", "/")} |`,
    ),
  ].join("\n");
  writeFileSync(join(out, "summary.md"), `${table}\n`);
  console.log(table);
  execFileSync("tar", [
    "-czf",
    join(out, "visual.tgz"),
    "-C",
    out,
    "pages",
    "summary.md",
  ]);
  execFileSync("rm", ["-r", join(out, "pages"), join(out, "raw")]);
  // A difference is for a person to judge; a page nobody could photograph is a failure.
  process.exit(
    failed.length || rows.some((row) => row.moved === Infinity) ? 1 : 0,
  );
}

/** Counts the pixels of `after` that are in neither picture of `before`, and draws before | after | those pixels in red. */
function difference(PNG, before, again, after) {
  const width = Math.max(before.width, after.width);
  const height = Math.max(before.height, again.height, after.height);
  const picture = new PNG({ width: width * 3 + 40, height });
  picture.data.fill(128);
  const at = (png, x, y) =>
    x < png.width && y < png.height
      ? png.data.readUInt32BE((y * png.width + x) * 4)
      : 0;
  const put = (x, y, value) =>
    picture.data.writeUInt32BE(value, (y * picture.width + x) * 4);
  let [moved, noise, left, top, right, bottom] = [0, 0, width, height, 0, 0];
  for (let y = 0; y < height; y++)
    for (let x = 0; x < width; x++) {
      const [was, still, is] = [
        at(before, x, y),
        at(again, x, y),
        at(after, x, y),
      ];
      if (was !== still) noise++;
      const differs = is !== was && is !== still;
      if (differs) {
        moved++;
        left = Math.min(left, x);
        top = Math.min(top, y);
        right = Math.max(right, x);
        bottom = Math.max(bottom, y);
      }
      put(x, y, was);
      put(width + 20 + x, y, is);
      put(2 * width + 40 + x, y, differs ? 0xff0000ff : 0xffffffff);
    }
  return {
    moved,
    noise,
    box: moved ? `${left},${top}–${right},${bottom}` : "",
    picture,
  };
}

/** One take: starts both apps of `tree` against stubs of its own and photographs every page in one look. */
async function shoot(tree, look, out, port) {
  const now = Number(process.env.NOW);
  // The stubs' clock stands still at the same instant in every take, and so does the browser's below.
  const Real = Date;
  globalThis.Date = class extends Real {
    constructor(...args) {
      super(...(args.length ? args : [now]));
    }
    static now = () => now;
  };
  mkdirSync(out, { recursive: true });
  const [scheme, width] = [look.split("-")[0], Number(look.split("-")[1])];
  const [consolePort, fixturePort, adminPort, stubPort] = [0, 1, 2, 3].map(
    (n) => Number(port) + n,
  );
  const { chromium } = await import(process.env.PW_MODULE);
  const { pages: selfhostPages } =
    await import("../console/scripts/shots-selfhost.mjs");
  const { pages: adminPages, fixture } =
    await import("../admin/scripts/shots.mjs");
  const { stubMachines, stubInspector } =
    await import("../console/scripts/machine-stub.mjs");
  const { terminalDetails } = await import("../console/scripts/pages-stub.mjs");
  const stub = await consoleStub();
  await new Promise((ready) => stub.listen(stubPort, "127.0.0.1", ready));

  const start = (app, at, env) =>
    spawn(
      "node",
      [
        "node_modules/next/dist/bin/next",
        "start",
        "-p",
        `${at}`,
        "-H",
        "127.0.0.1",
      ],
      {
        cwd: join(tree, app),
        env: { ...process.env, NEXT_TELEMETRY_DISABLED: "1", ...env },
        stdio: ["ignore", "ignore", "inherit"],
      },
    );
  const origins = {
    console: `http://127.0.0.1:${consolePort}`,
    admin: `http://127.0.0.1:${adminPort}`,
  };
  const fixtureOrigin = `http://127.0.0.1:${fixturePort}`;
  const apps = [
    start("console", consolePort, {
      PAPERBOAT_SERVER_URL: `http://127.0.0.1:${stubPort}`,
      WORKOS_REDIRECT_URI: `${origins.console}/auth/callback`,
    }),
    start("admin", adminPort, {
      ADMIN_ORIGIN: origins.admin,
      ADMIN_PAPERBOAT_SERVER_URL: fixtureOrigin,
      STATUS_API_URL: fixtureOrigin,
      STATUS_ADMIN_TOKEN: "fixture",
    }),
  ];
  process.on("exit", () => apps.forEach((app) => app.kill()));
  for (const origin of Object.values(origins)) await up(origin);

  const browser = await chromium.launch({
    executablePath: process.env.PW_CHROMIUM,
  });
  const found = {};
  const photograph = async (
    title,
    { origin, path, act, cookies, prepare, selfHosted },
  ) => {
    const name = `${title}-${look}`;
    if (!new RegExp(process.env.ONLY ?? "").test(name)) return;
    const notes = (found[name] = []);
    const context = await browser.newContext({
      viewport: { width, height: width > 600 ? 900 : 780 },
      ...(width < 600 && { hasTouch: true, isMobile: true }),
      colorScheme: scheme,
      reducedMotion: "reduce",
      timezoneId: "UTC",
      locale: "en-US",
    });
    context.setDefaultTimeout(15_000);
    try {
      await context.clock.setFixedTime(now);
      await context.addCookies(
        Object.entries(cookies).flatMap(([key, value]) =>
          value ? [{ name: key, value, url: origin }] : [],
        ),
      );
      await prepare?.(context);
      // What PAPERBOAT_SELF_HOSTED=true makes of this script (packages/ui/lib/runtime-config.ts): the self-hosted look.
      if (selfHosted)
        await context.route("**/runtime-config.js", (route) =>
          route.fulfill({
            contentType: "text/javascript",
            body: "window.__PB_CONFIG__={selfHosted:true};document.documentElement.dataset.selfHosted=''",
          }),
        );
      const page = await context.newPage();
      page.on("pageerror", (error) =>
        notes.push(`page error: ${error.message.slice(0, 120)}`),
      );
      const loaded = () =>
        page
          .waitForFunction(
            () =>
              !document.querySelector(
                '[data-state="loading"], main [data-slot="skeleton"]',
              ),
            undefined,
            { timeout: 15_000 },
          )
          .catch(() => notes.push("still loading"));
      await page.goto(origin + path, { timeout: 60_000 });
      await page.locator("main, h1, [role=tablist]").first().waitFor();
      await page
        .waitForLoadState("networkidle", { timeout: 5_000 })
        .catch(() => {});
      await loaded();
      await page.evaluate(() => document.fonts.ready);
      try {
        await act?.(page);
      } catch (error) {
        notes.push(`step failed: ${String(error.message).split("\n")[0]}`);
      }
      await loaded();
      // Two pictures in a row that agree: nothing moves any more.
      const picture = () =>
        page.screenshot({ fullPage: !act, animations: "disabled" });
      let [last, next] = [await picture(), undefined];
      for (let i = 0; i < 8; i++, last = next) {
        await new Promise((wait) => setTimeout(wait, 300));
        next = await picture();
        if (next.equals(last)) break;
      }
      writeFileSync(join(out, `${name}.png`), last);
    } catch (error) {
      notes.push(`failed: ${String(error.message).split("\n")[0]}`);
    }
    await context.close();
  };

  const onlyNetwork = width === 1024 || width === 1440 || width === 390 || width === 768;
  for (const [title, path, act, before, as] of onlyNetwork ? [] : adminPages) {
    for (const [prefix, session] of Object.entries({
      "": as ?? "admin",
      "none-": "admin-none",
    })) {
      // The empty lists, once: not the dialogs, not the pages of one thing.
      if (
        prefix &&
        (act ||
          as ||
          path.split("/").length > 2 ||
          title.startsWith("emergency"))
      )
        continue;
      before?.();
      fixture.pending.clear();
      const { problems, fixed } = fixture.world("admin");
      if (prefix)
        Object.assign(fixture.world("admin"), { problems: [], fixed: [] });
      await photograph(`admin-${prefix}${title}`, {
        origin: origins.admin,
        path,
        act,
        selfHosted: session.endsWith("-selfhost"),
        cookies: {
          "pb-operator-session": session,
          "pb-admin-csrf": "csrf-fixture",
        },
      });
      Object.assign(fixture.world("admin"), { problems, fixed });
    }
  }
  console.log(`${out} ${look}: admin done`);
  const inbox = {
    m1: [
      "quarterly-report.pdf",
      "backup-2026.tar.zst",
      "a-photo-with-a-really-long-name-from-the-phone.jpg",
    ].map((name, i) => ({
      id: `file_${i}`,
      name,
      size: 48_213 * 40 ** i,
      received_at: new Date(now - (i + 1) * 7_200_000).toISOString(),
    })),
  };
  const consolePages = [
    ...selfhostPages.map(
      ([title, path, act, signedOut, workspace, server = "selfhost"]) => [
        `own-${title}`,
        path,
        act,
        signedOut,
        workspace,
        server,
      ],
    ),
    ...lists,
  ];
  for (const [
    title,
    path,
    act,
    signedOut,
    workspace,
    server,
    scenario = "rows",
  ] of onlyNetwork ? consolePages.filter(([t]) => (width === 768 ? tabletTitles : wideTitles).includes(t)) : consolePages)
    await photograph(`console-${title}`, {
      origin: origins.console,
      path,
      act,
      selfHosted: server?.startsWith("selfhost"),
      cookies: {
        "pb-stub": server,
        ...(!signedOut && {
          "pb-dev-session": scenario,
          "pb-workspace": workspace ?? "personal",
        }),
      },
      prepare: async (context) => {
        await (path.endsWith("/inspect")
          ? stubInspector(context)
          : stubMachines(context, { inbox, terminals: terminalDetails }));
        // Tabs this browser remembers, for the page of one terminal.
        await context.addInitScript(
          ([key, ids]) =>
            localStorage.setItem(
              key,
              JSON.stringify({
                tabs: ids.map((pane) => ({ tree: { pane }, pane })),
                active: 0,
              }),
            ),
          [
            "pb-terminal-layout:acc_0:personal",
            ["term_1", "term_5", "term_6", "term_7", "term_8", "term_9"],
          ],
        );
        await context.route("**/environment-vault/worker.js*", (route) =>
          route.fulfill({
            contentType: "text/javascript",
            body: `(${vaultWorker})(${JSON.stringify(variables)})`,
          }),
        );
      },
    });
  console.log(`${out} ${look}: console done`);
  writeFileSync(join(out, `${look}.json`), JSON.stringify(found));
  await browser.close();
  process.exit(0);
}

export async function up(origin) {
  for (let i = 0; i < 120; i++) {
    try {
      if ((await fetch(`${origin}/login`, { redirect: "manual" })).status < 500)
        return;
    } catch {}
    await new Promise((wait) => setTimeout(wait, 500));
  }
  throw new Error(`${origin} did not start`);
}

// ---- the console's lists that shots-selfhost.mjs has no picture of ---------------------------------------------------------------

const click = (role, name) => (page) =>
  page.getByRole(role, { name }).first().click();
const opened = (name) => async (page) => {
  await page.getByRole("button", { name, exact: true }).first().click();
  await page.getByRole("dialog").waitFor();
};
/** New terminal's list of machines when every one is offline. */
const allOffline = async (page) => {
  await page.route(/\/v1\/machines\?/, async (route) => {
    const response = await route.fetch();
    const body = await response.json();
    for (const machine of body.data.items) Object.assign(machine, { online: false, state: "offline" });
    await route.fulfill({ response, json: body });
  });
  await opened("New terminal")(page);
  // The page came with the machines online; their next read says otherwise.
  await page.waitForResponse(/\/v1\/machines\?/, { timeout: 15000 });
  await page.waitForTimeout(500);
};
const unlock = (then) => async (page) => {
  await page
    .getByLabel("Environment password")
    .fill("a sufficiently long password");
  await page.getByRole("button", { name: "Unlock" }).click();
  await page.getByLabel("Environment password").waitFor({ state: "detached" });
  await then?.(page);
};
const recordings = click("tab", /^Recordings/);
/** The first row that opens something, for the pages whose row opens a sheet. */
const firstRow = async (page) => {
  await page
    .locator("[data-log-row]")
    .first()
    .getByRole("button")
    .first()
    .click();
  await page.getByRole("dialog").waitFor();
};

/** The first agent's "…" menu, and what `name` in it opens. */
const agentMenu = (name) => async (page) => {
  await page.locator("[data-agent]").first().getByLabel("Actions").click();
  if (!name) return page.getByRole("menu").waitFor();
  await page.getByRole("menuitem", { name }).click();
  await page.getByRole("alertdialog").waitFor();
};
const connectAgent = (then) => async (page) => {
  await page.getByRole("button", { name: "Connect agent" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Codex" }).waitFor();
  await then?.(page.getByRole("dialog"), page);
};

/** A machine row's "…" menu, and what `name` in it opens. */
const rowMenu = (alias, name) => async (page) => {
  await page.getByRole("button", { name: `Actions for ${alias}` }).first().click();
  if (!name) return page.getByRole("menu").waitFor();
  await page.getByRole("menuitem", { name }).click();
  await page.getByRole("alertdialog").or(page.getByRole("dialog")).waitFor();
};
/** The share dialog of a team's terminal under a workspace policy; `person` opens that person's menu. */
const shareUnder = (policy, { audience = "owner", emails = [], person } = {}) => async (page) => {
  await page.route(/terminal-sessions(\/term_1(\/sharing)?)?(\?|$)/, async (route) => {
    if (route.request().method() !== "GET") return route.continue();
    const response = await route.fetch();
    const body = (await response.text()).replaceAll('"id":"term_1"', '"id":"term_1","owner_team_id":"acme"');
    await route.fulfill({ response, body });
  });
  await page.route("**/browser-access-policy", (route) =>
    route.fulfill({
      json: {
        data: {
          terminal_session_id: "term_1",
          audience,
          allowed_emails: emails,
          interactive_emails: emails,
          generation: 2,
          updated_at: "2026-12-01T00:00:00Z",
          workspace_policy: { sharing: "anyone", can_type: [], everyone: "", people: {}, undecided: [], ...policy },
        },
      },
    }),
  );
  // From the machines page: a terminal has no main or h1 to wait for.
  await page.goto(new URL("/terminal/term_1", page.url()).href);
  await page.getByRole("button", { name: /^Share/ }).filter({ visible: true }).first().click();
  const dialog = page.getByRole("dialog");
  await dialog.waitFor();
  if (person) await dialog.locator("li", { hasText: person }).getByText("can watch").click();
};
const removeFromPage = async (page) => {
  await page.getByRole("button", { name: "Remove machine" }).first().click();
  await page.getByRole("alertdialog").or(page.getByRole("dialog")).waitFor();
};

/** Opens the config sync form of a machine's page; a commit without the button is photographed as it is. */
const syncForm = (name, dialog) => async (page) => {
  const button = page.getByRole("button", { name, exact: true });
  if (!(await button.waitFor({ timeout: 5000 }).then(() => true, () => false))) return;
  await button.click();
  if (dialog) await page.getByRole("dialog").waitFor();
};

/** As in shots-selfhost.mjs, then the pages-stub's scenario; no server name is Paperboat's own cloud. */
export const lists = [
  ["machines", "/"],
  ["machines-many", "/", undefined, false, "personal", "", "many"],
  ["machines-empty", "/", undefined, false, "personal", "", "empty"],
  ["machines-recipes", "/?tab=recipes"],
  ["machines-services", "/?tab=services"],
  ["machines-team", "/", undefined, false, "acme"],
  // An app machine (a phone), connected and away: its page, its row's menu and both remove dialogs.
  ...["rows", "away"].flatMap((state) =>
    [
      ["page", "/machines/m5"],
      ["menu", "/", rowMenu("Pixel 9")],
      ["menu-remove", "/", rowMenu("Pixel 9", "Remove machine")],
      ["page-remove", "/machines/m5", removeFromPage],
    ].map(([name, path, act]) => [`phone-${state}-${name}`, path, act, false, "personal", "", state]),
  ),
  // The machine with a real length of name and ID, and the dialogs that carry it.
  ["long-machine", "/machines/machine_8fe5aebf-a265-406e-99a5-5d6aed3ef272"],
  ["long-config", "/machines/machine_8fe5aebf-a265-406e-99a5-5d6aed3ef272/config"],
  ["long-logs", "/machines/machine_8fe5aebf-a265-406e-99a5-5d6aed3ef272/logs"],
  [
    "long-device",
    "/machines/machine_8fe5aebf-a265-406e-99a5-5d6aed3ef272/services",
    async (page) => {
      await opened("New service")(page);
      await page.getByRole("dialog").getByRole("button", { name: "Device" }).click();
    },
  ],
  ["long-terminals-closed", "/terminals", click("tab", /^Closed/)],
  ["share-file", "/files", opened("Share files")],
  ["vault-new", "/environment/vaults", opened("New vault")],
  ["region-add", "/network/regions", opened("Add region")],
  ["machine-app", "/machines/m5"],
  ["machine-app-tags", "/machines/m5", opened("Edit tags")],
  ["add-machine", "/", opened("Add machine")],
  ...[
    "",
    "terminals",
    "tunnels",
    "services",
    "files",
    "config",
    "usage",
    "logs",
  ].map((tab) => [
    `machine-${tab || "overview"}`,
    `/machines/m1/${tab}`.replace(/\/$/, ""),
  ]),
  ["machine-environment", "/machines/m1/environment", unlock()],
  ["machine-terminals-recordings", "/machines/m1/terminals", recordings],
  ["machine-terminals-recordings-team", "/machines/m1/terminals", recordings, false, "acme"],
  ["machine-terminals-recordings-address", "/machines/m1/terminals?view=recordings"],
  ["machine-terminals-recordings-offline", "/machines/m4/terminals", recordings],
  ["machine-terminals-recordings-no-terminals", "/machines/m1/terminals", recordings, false, "personal", "", "noterminals"],
  ["terminals", "/terminals"],
  ["terminals-new", "/terminals", opened("New terminal")],
  ["terminals-new-no-machine", "/terminals", opened("New terminal"), false, "personal", "", "empty"],
  ["terminals-new-all-offline", "/terminals", allOffline],
  ["terminals-many", "/terminals", undefined, false, "personal", "", "many"],
  ["terminal-tabs", "/terminals/term_1"],
  ["terminal-tabs-end", "/terminals/term_9"],
  ["terminals-recordings", "/terminals", recordings],
  ["terminals-recordings-address", "/terminals?view=recordings"],
  ["terminals-recordings-team", "/terminals", recordings, false, "acme"],
  ["tunnels", "/tunnels"],
  ["tunnels-many", "/tunnels", undefined, false, "personal", "", "many"],
  ["tunnels-team", "/tunnels", undefined, false, "acme"],
  ["tunnels-nothing-found", "/tunnels?q=zzz"],
  ["tunnel", "/tunnels/tunnel_t1"],
  ["tunnel-paused-by-plan", "/tunnels/tunnel_t7"],
  ["tunnel-ended-lasting", "/tunnels/tunnel_e_lasting"],
  ["tunnel-ended-temporary", "/tunnels/tunnel_e0"],
  ["tunnels-ended-menu-lasting", "/tunnels?state=ended", rowMenu("ended-docs")],
  ["tunnels-ended-menu-temporary", "/tunnels?state=ended", rowMenu("ended-reef-0")],
  ["tunnel-add-hostname", "/tunnels/tunnel_t1", opened("Add")],
  [
    "tunnel-add-hostname-path",
    "/tunnels/tunnel_t1",
    async (page) => {
      await opened("Add")(page);
      const path = page.getByRole("button", { name: "Add a path" });
      if (await path.count()) await path.click(); // a commit without the button always shows the field
    },
  ],
  [
    "service-panel",
    "/?tab=services&service=svc2",
    (page) => page.getByText("Create tunnel").waitFor(),
  ],
  [
    "service-panel-tunnel",
    "/?tab=services&service=svc1",
    (page) => page.getByRole("dialog").waitFor(),
  ],
  [
    "service-new-tunnel",
    "/?tab=services&service=svc2",
    async (page) => {
      await page.getByRole("button", { name: "Create tunnel" }).click();
      await page.getByText("Who can open it").waitFor();
    },
  ],
  ["tunnel-requests", "/tunnels/tunnel_t1/inspect"],
  [
    "tunnel-request",
    "/tunnels/tunnel_t1/inspect",
    async (page) => {
      await page.locator("[data-capture-id]").first().click();
      await page.locator("[data-capture-detail]:visible").waitFor();
    },
  ],
  ["files", "/files"],
  ["files-machine", "/files?machine=m1"],
  ["files-many", "/files", undefined, false, "personal", "", "many"],
  ["config-start", "/machines/m1/config", undefined, false, "personal", "", "unsynced"],
  ["config-start-terms", "/machines/m1/config", syncForm("Review and start", true), false, "personal", "", "unsynced"],
  ["config-start-command", "/machines/m1/config", syncForm("Use the command instead"), false, "personal", "", "unsynced"],
  ["config-start-offline", "/machines/m4/config"],
  ["config-change", "/machines/m1/config", syncForm("Change")],
  ["config-request", "/machines/m2/config"],
  ["config-request-accept", "/machines/m2/config", syncForm("Accept")],
  ["config-request-bell", "/config", syncForm(/^Requests/)],
  ["config", "/config"],
  ["config-team", "/config", undefined, false, "acme"],
  ["recipes", "/recipes"],
  ["recipes-new", "/recipes/new"],
  ["logs", "/logs"],
  ["logs-event", "/logs", firstRow],
  ["logs-network", "/logs?view=network"],
  ["logs-streaming", "/logs?view=streaming", undefined, false, "acme"],
  ["logs-connection", "/logs?view=network", firstRow],
  ["environment-locked", "/environment"],
  ["environment", "/environment", unlock()],
  ["environment-team", "/environment", unlock(), false, "acme"],
  ["environment-vaults", "/environment/vaults"],
  ["environment-vault", "/environment/vaults/ci-secrets", unlock()],
  ["environment-settings", "/environment/settings"],
  [
    "environment-settings-team",
    "/environment/settings",
    undefined,
    false,
    "acme",
  ],
  ["regions", "/network/regions"],
  ["regions-own", "/network/regions", undefined, false, "personal", "", "own"],
  ["region", "/network/regions/eu", undefined, false, "personal", "selfhost"],
  ["domains", "/network/domains"],
  ["usage", "/usage"],
  ["usage-team", "/usage", undefined, false, "acme"],
  ["access", "/access"],
  ["access-test", "/access?tab=test"],
  ["access-history", "/access?tab=history"],
  [
    "access-history-diff",
    "/access?tab=history",
    async (page) => {
      await page.getByRole("button", { name: "Diff", exact: true }).first().click();
      await page.locator("[data-policy-diff]").waitFor();
    },
  ],
  ["access-mine", "/access", undefined, false, "acme", "", "member"],
  ["access-agents-team", "/access?tab=agents", undefined, false, "acme"],
  ["access-new-rules", "/access", undefined, false, "acme", "newrules"],
  ["maintainer-machine", "/machines/m1", undefined, false, "acme", "maintainer", "member"],
  ["maintainer-menu", "/", rowMenu("homelab"), false, "acme", "maintainer", "member"],
  ...[
    ["no-rule", {}],
    ["only-watch", { everyone: "viewer" }],
    [
      "one-person",
      { people: { "bo@example.test": "viewer", "cy@example.test": "none" } },
      {
        audience: "specific_emails",
        emails: ["ana@example.test", "bo@example.test", "cy@example.test"],
        person: "bo@example.test",
      },
    ],
    [
      "outside",
      { people: { "bo@example.test": "viewer" }, undecided: ["*@company.test", "cy@elsewhere.test"] },
      { audience: "specific_emails", emails: ["bo@example.test", "*@company.test", "cy@elsewhere.test"] },
    ],
    ["emails-only", { sharing: "emails" }],
    ["off", { sharing: "off" }, { audience: "team" }],
  ].map(([name, policy, over]) => [
    `terminal-share-${name}`,
    "/",
    shareUnder(policy, over),
    false,
    "acme",
  ]),
  ["access-tokens", "/access?tab=tokens"],
  ["access-tokens-team", "/access?tab=tokens", undefined, false, "acme"],
  ["access-token-new", "/access/tokens/new"],
  ["agents", "/access?tab=agents"],
  ["agents-empty", "/access?tab=agents", undefined, false, "personal", "", "empty"],
  ["agents-menu", "/access?tab=agents", agentMenu()],
  ["agents-disconnect", "/access?tab=agents", agentMenu("Disconnect")],
  [
    "agents-permissions",
    "/access?tab=agents",
    async (page) => {
      await page.getByRole("button", { name: "Claude Code" }).click();
      await page.getByRole("checkbox", { name: /^Teams/ }).click();
    },
  ],
  ["agents-connect", "/access?tab=agents", connectAgent()],
  [
    "agents-connect-all",
    "/access?tab=agents",
    connectAgent(async (dialog) => {
      await dialog.getByRole("button", { name: "Show all" }).click();
      await dialog.getByRole("button", { name: "Warp" }).waitFor();
    }),
  ],
  [
    "agents-connect-search",
    "/access?tab=agents",
    connectAgent((dialog) =>
      dialog.getByPlaceholder("Search apps").fill("cursor"),
    ),
  ],
  ...[
    ["claude", "Claude"],
    ["claude-code", "Claude Code"],
    ["chatgpt", "ChatGPT"],
    ["codex", "Codex"],
    ["grok-build", "Grok Build"],
    ["vscode", "VS Code"],
    ["opencode", "OpenCode"],
    ["other", "Another agent"],
  ].map(([id, name]) => [
    `agents-connect-${id}`,
    "/access?tab=agents",
    connectAgent(async (dialog) => {
      await dialog.getByRole("button", { name, exact: true }).click();
      await dialog.getByText(/^Waiting for .* to connect$/).waitFor();
    }),
  ]),
  [
    "agents-connect-local",
    "/access?tab=agents",
    connectAgent(async (dialog) => {
      await dialog
        .getByRole("button", { name: "Claude Code", exact: true })
        .click();
      await dialog.getByRole("button", { name: "On this computer" }).click();
      await dialog.getByText("pb mcp install claude-code").waitFor();
    }),
  ],
  [
    "agents-connected",
    "/access?tab=agents",
    connectAgent(async (dialog, page) => {
      await dialog.getByRole("button", { name: "Codex", exact: true }).click();
      await dialog.getByText("Waiting for Codex to connect").waitFor();
      await page.route("**/api/v1/mcp-clients", (route) =>
        route.fulfill({
          json: {
            data: {
              total: 1,
              pagination: { total: 1, next_offset: null },
              items: [
                {
                  id: "agent_9",
                  client_id: "client_9",
                  client_name: "codex-mcp-client",
                  connected_at: "2026-12-01T00:00:00Z",
                  last_used_at: null,
                  write_toolsets: [],
                  write_updated_at: null,
                },
              ],
            },
          },
        }),
      );
      await dialog.getByText("Connected", { exact: true }).waitFor();
    }),
  ],
  ["agents-logs", "/logs?area=agents"],
  ["agents-logs-event", "/logs?area=agents", firstRow],
  ["teams", "/team", undefined, false, "personal", "", "teams"],
  ["team", "/team", undefined, false, "acme"],
  ["team-invitations", "/team", click("tab", /^Invitations/), false, "acme"],
  ["team-security", "/team?team=acme&tab=security", undefined, false, "acme"],
  ["team-sign-in", "/team/sign-in?team=acme", undefined, false, "acme"],
  ["billing", "/billing"],
  ["billing-team", "/billing", undefined, false, "acme"],
  ["account", "/account"],
  ["not-found", "/no-such-page"],
];

/** pages-stub.mjs, with rows for the lists it has none for. */
export async function consoleStub() {
  const { server, complete, schemaOf } =
    await import("../console/scripts/pages-stub.mjs");
  const ago = (hours) => new Date(Date.now() - hours * 3_600_000).toISOString();
  const ana = {
    id: "acc_0",
    display_name: "Ana Kovač",
    email: "ana@example.test",
  };
  const homelab = { id: "m1", name: "homelab" };
  const service = (id, name, kind, over) => ({
    id,
    name,
    kind,
    scope: "machine",
    machine_id: "m1",
    machine_alias: "homelab",
    fqdn: `${name}.homelab.boats.example.test`,
    created_by: ana,
    created_at: ago(24),
    can_manage: true,
    reachable_by_you: true,
    ...over,
  });
  const services = [
    service("svc1", "jellyfin", "port", { port: 8096 }),
    service("svc2", "nas", "host", {
      target: "192.168.1.20",
      ports: [22, 80, 445, 5432],
      address: "127.100.128.7",
    }),
    service("svc3", "office", "subnet", {
      target: "192.168.1.0/24",
      ports: [],
      host_count: 4,
    }),
    service("svc4", "grafana", "port", {
      port: 3000,
      scope: "top_level",
      fqdn: "grafana.boats.example.test",
      reachable_by_you: false,
    }),
  ];
  const recipe = (id, name, over) => ({
    id,
    name,
    workspace: "personal",
    revision: 2,
    recipe: {
      tags: ["ci", "linux"],
      env: { vaults: ["ci-secrets"], shell: true },
    },
    created_by: ana.id,
    created_by_name: ana.display_name,
    created_at: ago(400),
    updated_at: ago(30),
    expires_at: ago(-700),
    last_used_at: ago(3),
    machines: 4,
    max_machines: 20,
    ...over,
  });
  const event = (n, action, area, phrase, over) => ({
    id: `evt_${n}`,
    occurred_at: ago(n * 5),
    workspace: "personal",
    action,
    area,
    phrase,
    actor: { kind: "user", ...ana },
    target: { kind: "machine", id: "m1", name: "homelab" },
    machine: homelab,
    result: "success",
    details: {},
    ...over,
  });
  const agentEvents = [
    ["tool_called", { tool: "tunnel_create", outcome: "ok" }],
    ["tool_called", { tool: "machine_revoke", outcome: "denied" }],
    ["tool_called", { tool: "service_publish", outcome: "error" }],
    ["permissions_changed", { gained: ["network"], lost: ["tunnels"] }],
    ["sign_in_expired", {}],
    ["disconnected", {}],
    ["connected", { toolsets: ["machines", "tunnels", "network", "team"] }],
  ].map(([action, details], i) => {
    const called = action === "tool_called";
    return event(i + 1, `agent.${action}`, "agents", "", {
      actor: { kind: called ? "agent" : "user", ...ana },
      target: { kind: "user", id: ana.id },
      machine: undefined,
      ...(details.outcome === "denied" && {
        result: "denied",
        reason: "toolset_not_granted",
      }),
      details: {
        client_name: "claude-code",
        client_id: "client_01HXYZ",
        authorization_id: "agent_1",
        ...(called && { source: "hosted", duration_ms: 412 }),
        ...details,
      },
    });
  });
  const flow = (n, protocol, over) => ({
    id: `flow_${n}`,
    started_at: ago(n * 2),
    last_seen: ago(n * 2 - 1),
    ended_at: ago(n * 2 - 1),
    duration_ms: 3_600_000,
    open: false,
    source: {
      account_id: ana.id,
      email: ana.email,
      machine_id: "m2",
      machine_name: "macbook",
    },
    destination: { machine_id: "m1", machine_name: "homelab", target: "" },
    protocol,
    path: { mode: "direct", node_id: "" },
    bytes_up: 48_213,
    bytes_down: 9_120_441,
    outcome: "allowed",
    reason: "",
    count: 1,
    access_session_id: `access_${n}`,
    ...over,
  });
  const member = (account_id, role, env_permission, grant_epoch) => ({
    account_id,
    membership_generation: 1,
    role,
    active: true,
    grant_epoch,
    env_permission,
  });
  const answers = [
    [
      /^services$/,
      () => ({
        items: services,
        total: 4,
        pagination: { limit: 50, offset: 0, total: 4, next_offset: null },
      }),
    ],
    [
      /^workspaces\/[^/]+\/recipes$/,
      () => ({
        pagination: { total: 2, next_offset: null },
        items: [
          recipe("rcp_1", "ci-runner"),
          recipe("rcp_2", "a-recipe-with-a-rather-long-name-for-gpu-boxes", {
            recipe: {},
            machines: 0,
            max_machines: undefined,
            last_used_at: null,
          }),
          recipe("rcp_3", "old-lab", { expires_at: ago(10), machines: 1 }),
        ],
      }),
    ],
    [
      /^activity$/,
      (_, params) => ({
        items: params.get("area") === "agents" ? agentEvents : [
          event(1, "machine.renamed", "machines", "Renamed a machine"),
          event(2, "terminal.opened", "sessions", "Opened a terminal"),
          event(
            3,
            "access.denied",
            "network",
            "Tried to open a private service",
            { result: "denied", reason: "policy_denied" },
          ),
          event(4, "tunnel.created", "network", "Created a tunnel", {
            target: { kind: "tunnel", id: "tunnel_t1", name: "grafana" },
          }),
          event(30, "account.signed_in", "account", "Signed in", {
            target: { kind: "account", id: ana.id, name: ana.email },
            machine: undefined,
          }),
        ],
        retention_days: 30,
      }),
    ],
    [
      /^flows$/,
      () => ({
        items: [
          flow(1, "terminal"),
          flow(2, "ssh", {
            destination: {
              machine_id: "machine_8fe5aebf-a265-406e-99a5-5d6aed3ef272",
              machine_name: "container-20261226t005315z",
              target: "",
            },
            path: {
              mode: "relay",
              node_id: "node_dd2ed3a5-85d9-4b02-bfa0-9c9d0bb0655c",
              node_name: "Mumbai 1",
            },
          }),
          flow(3, "private_tcp", {
            destination: {
              machine_id: "m1",
              machine_name: "homelab",
              target: "127.0.0.1:5432",
            },
            outcome: "denied",
            reason: "policy_denied",
            bytes_up: 0,
            bytes_down: 0,
          }),
          flow(9, "file_transfer", { count: 12 }),
          // One row of each kind: a named device counted, the exit node, the console's files, a phone's refusal.
          flow(10, "private_tcp", { count: 12345, bytes_up: 99_900_000, bytes_down: 99_900_000, destination: { machine_id: "m1", machine_name: "homelab", target: "nas:445" } }),
          flow(11, "exit_node", { count: 48, bytes_up: 1_062_204_000, bytes_down: 1_062_204_000, path: { mode: "relay", node_id: "node_dd2ed3a5-85d9-4b02-bfa0-9c9d0bb0655c", node_name: "Mumbai" } }),
          flow(12, "files", { source: { account_id: ana.id, email: ana.email, machine_id: "", machine_name: "Console" }, path: { mode: "edge", node_id: "" } }),
          flow(13, "private_tcp", {
            source: { account_id: ana.id, email: ana.email, machine_id: "", machine_name: "App" },
            destination: { machine_id: "m1", machine_name: "homelab", target: "web:3000" },
            path: { mode: "server", node_id: "" },
            outcome: "denied",
            reason: "port_not_allowed",
            bytes_up: 0,
            bytes_down: 0,
            count: 5,
          }),
        ],
        retention_days: 30,
        dropped: 0,
      }),
    ],
    [
      /^environment-vault$/,
      () => ({
        issuer: "https://api.example.test",
        // Whole: the stub's own filler does not look into a oneOf.
        vault: {
          issuer: "https://api.example.test",
          account_id: ana.id,
          generation: 1,
          document_id: `sha256:${"0".repeat(64)}`,
          envelope: "sealed",
        },
      }),
    ],
    [/^environment\/grants$/, () => ({ grants: [] })],
    [
      /^environment\/records$/,
      (workspace) => ({
        items: variables.map(({ team, machine }, i) => ({
          workspace_id: workspace,
          owner_kind: team && workspace !== "personal" ? "team" : "personal",
          owner_id: team && workspace !== "personal" ? workspace : ana.id,
          machine_id: machine ?? "",
          record_id: `rec_${i}`,
          sequence: i + 1,
          key_epoch: 1,
          revision: 1,
        })),
      }),
    ],
    [
      /^workspaces\/[^/]+\/env-vaults$/,
      () => ({
        vaults: [
          {
            name: "ci-secrets",
            key_epoch: 1,
            revision: 3,
            wraps: [],
            recipes: ["ci-runner", "old-lab"],
          },
          {
            name: "staging",
            key_epoch: 1,
            revision: 1,
            wraps: [],
            recipes: [],
          },
        ],
      }),
    ],
    [
      /^workspaces\/[^/]+\/env-vaults\/[^/]+$/,
      () => ({
        vault: {
          name: "ci-secrets",
          key_epoch: 1,
          revision: 3,
          wraps: [],
          recipes: ["ci-runner", "old-lab"],
          envelope: "sealed",
        },
      }),
    ],
    [
      /^environment\/teams\/acme$/,
      () => ({
        team_id: "acme",
        owner_account: ana.id,
        generation: 1,
        key_epoch: 2,
        members: [
          member("acc_0", "owner", "write", 2),
          member("acc_1", "admin", "read", 1),
          member("acc_2", "member", "", 0),
        ],
        entitled: true,
        record_sequence: 4,
      }),
    ],
  ];
  return createServer((request, response) => {
    const url = new URL(request.url, "http://stub");
    const path = decodeURIComponent(url.pathname.replace(/^\/v1\//, ""));
    const answer =
      request.method === "GET" &&
      answers.find(([pattern]) => pattern.test(path));
    if (!answer) return server.emit("request", request, response);
    response.writeHead(200, {
      "content-type": "application/json",
      "cache-control": "no-store",
    });
    response.end(
      JSON.stringify(
        complete(schemaOf(path), {
          data: answer[1](
            url.searchParams.get("workspace") ?? "personal",
            url.searchParams,
          ),
        }),
      ),
    );
  });
}

export const variables = [
  { name: "API_TOKEN" },
  { name: "API_TOKEN", machine: "m1" },
  { name: "DATABASE_URL", team: true },
  {
    name: "A_VARIABLE_WITH_A_NAME_THAT_IS_LONGER_THAN_A_PHONE_IS_WIDE",
    team: true,
  },
];

/** In place of the browser's encryption worker: opens for any password and knows only the names above. */
export function vaultWorker(variables) {
  const replies = {
    unlock: () => ({}),
    "record-names": () => ({ names: variables.map(({ name }) => ({ name })) }),
    "named-vault-values": () => ({
      names: ["DEPLOY_KEY", "REGISTRY_PASSWORD"],
    }),
  };
  self.onmessage = ({ data: { id, request } }) => {
    const reply = replies[JSON.parse(request).action];
    self.postMessage({
      id,
      reply: JSON.stringify(
        reply ? { data: reply() } : { error: "The stub does not answer this." },
      ),
    });
  };
}

if (process.argv[1]?.endsWith("/web-visual-diff.mjs")) {
  if (process.argv[2] === "shoot") await shoot(...process.argv.slice(3));
  else await compare(...process.argv.slice(2).map((path) => resolve(path)));
}
