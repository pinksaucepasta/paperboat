// What a page shows while it loads must be the loaded page: opens every page, tab and dialog of the console or the admin panel
// with slow answers, looks at every frame on the way, and fails when a frame is laid out differently or something jumps.
//   node tools/ci/web-loading.mjs console|admin OUT     the app is built; PW_MODULE, PW_CHROMIUM; ONLY=<pattern of page names>;
//                                                    LOOKS=light-1280,dark-360 (these two by default); PICTURES=1; REPORT=1: never fails;
//                                                    SHARD and SHARDS: this machine's part of the pages (1-based)
// Ways a page comes on screen, each with answers after 0.4 to 0.9 s, so its parts arrive one after another:
//   open    by its address, as a first visitor;   again   the same, as a visitor whose lists remember their length;
//   click   from another page;                    back    from the browser's history, everything still known: no placeholder at all;
//   switch  from another workspace, for the lists;
//   act     what is opened on a page: a dialog, a sheet, a tab.
// OUT/summary.md is the table and OUT/results.json its numbers; OUT/pictures has the placeholder and the loaded page.
import { spawn } from "node:child_process";
import { mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { availableParallelism } from "node:os";
import { join } from "node:path";

const [app, out] = process.argv.slice(2);
const root = new URL("../../", import.meta.url).pathname;
const only = new RegExp(process.env.ONLY ?? "");
const looks = (process.env.LOOKS || "light-1280,dark-360").split(",");
const [appPort, stubPort] = app === "admin" ? [4410, 4411] : [4400, 4401];
const origin = `http://127.0.0.1:${appPort}`;
process.env.FIXTURE_PORT = `${stubPort}`;
mkdirSync(join(out, "pictures"), { recursive: true });
const { chromium } = await import(process.env.PW_MODULE);
const { up, lists, consoleStub, vaultWorker, variables } = await import("./web-visual-diff.mjs");
const wait = (ms) => new Promise((done) => setTimeout(done, ms));

// ---- the pages -------------------------------------------------------------------------------------------------------------------

/** A page's name, path, what to do on it, its cookies, and what the stub must be in first. */
let pages;
let prepare = async () => {};
/** The same for every try, and different between the reads of one page. */
const delayOf = (path) => [400, 650, 900][[...path.split("?")[0]].reduce((sum, c) => sum + c.charCodeAt(0), 0) % 3];

if (app === "admin") {
  const { pages: all, fixture } = await import("../../admin/tools/shots.mjs");
  const plain = ([, path, act, , as]) => !act && !as && path.split("/").length === 2;
  const page = (prefix, session) => ([name, path, act, before, as]) => ({
    name: prefix + name,
    path,
    act,
    before,
    cookies: { "pb-operator-session": as ?? session, "pb-admin-csrf": "csrf-fixture" },
  });
  pages = [
    ...all.filter(([name]) => !/login|selfhost-link/.test(name)).map(page("", "admin")),
    ...all.filter(plain).filter(([name]) => !name.startsWith("emergency")).map(page("none-", "admin-none")),
  ];
  fixture.pending.clear();
} else {
  const { stubMachines, stubInspector } = await import("../../console/tools/machine-stub.mjs");
  const { terminalDetails } = await import("../../console/tools/pages-stub.mjs");
  const { pages: selfhost } = await import("../../console/tools/shots-selfhost.mjs");
  const stub = await consoleStub();
  const { createServer } = await import("node:http");
  await new Promise((ready) =>
    createServer(async (request, response) => {
      // The console sends the visitor's cookies on, from its server and from the browser.
      if (/pb-slow=1/.test(request.headers.cookie ?? "")) await wait(delayOf(request.url));
      stub.emit("request", request, response);
    }).listen(stubPort, "127.0.0.1", ready),
  );
  const page = (prefix) => ([name, path, act, signedOut, workspace, server = "", scenario = "rows"]) => ({
    name: prefix + name,
    path,
    act,
    signedOut,
    cookies: { "pb-stub": server, "pb-dev-session": scenario, "pb-workspace": workspace ?? "personal" },
  });
  const empty = ["/", "/terminals", "/tunnels", "/files", "/recipes", "/logs", "/team", "/config", "/access?tab=tokens"];
  pages = [
    ...lists.filter(([name]) => !/^agents-connect-(?!all)|^agents-connected|menu/.test(name)).map(page("")),
    ...empty.map((path) =>
      page("none-")([path.replace(/\W+/g, "-").replace(/^-$/, "machines").replace(/^-/, ""), path, undefined, false, "personal", "", "empty"]),
    ),
    ...selfhost.map(([name, path, act, out, workspace, server = "selfhost"]) => page("own-")([name, path, act, out, workspace, server])),
  ]
    // The sign-in pages have checks of their own; the way back from GitHub is a step being done, not a page that loads.
    .filter((one) => !one.signedOut && !/team-back/.test(one.name));
  const inbox = {
    m1: ["quarterly-report.pdf", "backup-2026.tar.zst"].map((name, i) => ({
      id: `file_${i}`,
      name,
      size: 48_213 * 40 ** i,
      received_at: new Date(Date.now() - (i + 1) * 7_200_000).toISOString(),
    })),
  };
  prepare = async (context, { path, name }) => {
    // What PAPERBOAT_SELF_HOSTED=true makes of this script.
    if (name.startsWith("own-"))
      await context.route("**/runtime-config.js", async (route) => {
        const response = await route.fetch();
        await route.fulfill({ response, body: `${await response.text()};document.documentElement.dataset.selfHosted=""` });
      });
    await (path.endsWith("/inspect") ? stubInspector(context) : stubMachines(context, { inbox, ...(path.startsWith("/terminals/") && { terminals: terminalDetails }) }));
    await context.route("**/environment-vault/worker.js*", (route) =>
      route.fulfill({ contentType: "text/javascript", body: `(${vaultWorker})(${JSON.stringify(variables)})` }),
    );
  };
}
const [shard, shards] = [Number(process.env.SHARD || 1), Number(process.env.SHARDS || 1)];
pages = pages.filter(({ name }) => only.test(name)).filter((_, index) => index % shards === shard - 1);

// ---- what is on screen, frame by frame -------------------------------------------------------------------------------------------

/** Runs in the page before its own scripts: notes every painted frame in which something changed. */
function record() {
  const frames = (window.__frames = []);
  window.__shifts = [];
  let last = "";
  const halfRead = new WeakSet();
  // What the visitor did last: a step before it is another state of the page, not one of its loading.
  for (const event of ["pointerdown", "keydown", "input"])
    addEventListener(event, () => (window.__acted = performance.now()), { capture: true, passive: true });
  const shown = () => {
    const items = [];
    // Where the browser is in the HTML it still reads: the last element, and all it is in.
    const unread = new Set();
    if (document.readyState === "loading") for (let el = document.body; el; el = el.lastElementChild) unread.add(el);
    // Read in part: a button without its words yet; a table or a row whose parts still share the room with fewer; a tab bar
    // without all of the script that scrolls it.
    const inPart = (el) => {
      if (!unread.size) return false;
      while (el && !unread.has(el)) el = el.parentElement;
      if (el?.closest("main") && el.lastElementChild?.matches("script")) return true;
      const { display, flexDirection } = el ? getComputedStyle(el) : {};
      return Boolean(el?.closest("table")) || el?.matches("button, a") || (/flex/.test(display) && /^row/.test(flexDirection));
    };
    const partly = [];
    for (const el of document.body?.querySelectorAll("*") ?? []) {
      const tag = el.tagName.toLowerCase();
      // A part some records have (KeptPart), which keeps its height only: what is in it is not compared.
      const part = el.closest("[data-kept]");
      if (part && part !== el) continue;
      const skeleton = Boolean(part) || el.dataset?.slot === "skeleton";
      const control = ["input", "textarea", "button"].includes(tag) || ["tab", "checkbox", "switch", "radio"].includes(el.getAttribute("role"));
      const own = [...el.childNodes].filter((node) => node.nodeType === 3).map((node) => node.textContent);
      const text = own.join("").replace(/\s+/g, " ").trim();
      if (!text && !skeleton && !control && !["svg", "img", "canvas"].includes(tag)) continue;
      if (el.closest(".sr-only")) continue;
      if (tag === "script" || tag === "style" || tag === "noscript" || (el.closest("svg") && tag !== "svg")) continue;
      // The sky of the card and the boat of the brand bar are decoration; toasts and tooltips come over the page.
      if (el.closest("[data-paperboat-card] > [aria-hidden], [data-brand-bar], [data-sonner-toaster], [role=tooltip], [aria-hidden=true][inert]"))
        continue;
      const r = el.getBoundingClientRect();
      if (r.width < 2 || r.height < 2 || r.bottom <= 0 || r.top >= innerHeight || r.left >= innerWidth || r.right <= 0) continue;
      const style = getComputedStyle(el);
      if (style.visibility === "hidden" || style.opacity === "0" || style.clipPath === "inset(50%)") continue;
      if (unread.has(el) || inPart(el)) {
        partly.push(items.length);
        halfRead.add(el.closest("table") ?? el);
      }
      items.push({
        x: Math.round(r.x),
        y: Math.round(r.y),
        w: Math.round(r.width),
        h: Math.round(r.height),
        text: text.slice(0, 80),
        label: control ? (el.getAttribute("aria-label") || el.placeholder || el.textContent || "").trim().slice(0, 60) : "",
        tag,
        control,
        skeleton,
        kept: Boolean(part),
        // A control's own small icon (a row's "…") comes with its control; it needs no placeholder.
        small: tag === "svg" && r.width <= 16 && Boolean(el.closest("button")),
        page: Boolean(el.closest("main")),
        dialog: Boolean(el.closest("[role=dialog], [role=alertdialog]")),
      });
    }
    return { items, partly };
  };
  const look = () => {
    if (!document.body) return;
    const { items, partly } = shown();
    const view = {
      path: location.pathname + location.search,
      dialogs: document.querySelectorAll("[role=dialog], [role=alertdialog]").length,
      tab: [...document.querySelectorAll("[role=tab][aria-selected=true]")]
        .filter((el) => el.getClientRects().length)
        .map((el) => el.dataset.tab ?? el.textContent)
        .join(),
    };
    const now = JSON.stringify([items, view]);
    if (now === last) return;
    last = now;
    if (frames.length < 400) frames.push({ t: performance.now(), items, partly, view, reading: document.readyState === "loading" });
  };
  const tick = () => {
    look();
    requestAnimationFrame(tick);
  };
  requestAnimationFrame(tick);
  new PerformanceObserver((list) => {
    for (const entry of list.getEntries())
      // What moves in the half second after a click or a key is what the person asked for (web.dev, CLS).
      if (!entry.hadRecentInput) window.__shifts.push({
        t: entry.startTime,
        value: entry.value,
        partly: entry.sources.every(({ node }) => node && halfRead.has((node.closest ? node : node.parentElement)?.closest("table") ?? node)),
        dialog: entry.sources.some(({ node }) => (node?.closest ? node : node?.parentElement)?.closest("[role=dialog], [role=alertdialog]")),
        nodes: entry.sources.map(({ node }) => (node?.outerHTML ?? node?.textContent ?? "?").slice(0, 110)),
      });
  }).observe({ type: "layout-shift", buffered: true });
}

// ---- the comparison --------------------------------------------------------------------------------------------------------------

// Fixed text: JSX text and label/title props in the source. Not fixed: text inside a conditional branch (after ?, :, && or ||), and
// any string the code also uses as a value (`label: "Ready"`), which can be data in one place even where it is a label in another.
const fixed = new Set();
const values = new Set();
for (const dir of [app, "packages/ui"].flatMap((base) => ["components", "app", "lib"].map((part) => `${base}/${part}/`))) {
  let files = [];
  try {
    files = readdirSync(join(root, dir), { recursive: true }).filter((file) => /\.tsx?$/.test(file) && !/\.test\./.test(file));
  } catch {}
  for (const file of files) {
    const src = readFileSync(join(root, dir, file), "utf8");
    for (const m of src.matchAll(/(?:[:?]|return)\s*["“]([^"\n]+)["”]/g)) values.add(m[1]);
    if (!file.endsWith(".tsx")) continue;
    for (const m of src.matchAll(/<[A-Za-z][\w.]*\b[^<>]*>([^<>{}]+)(?=<)/g)) {
      // Nor what a row of a list says, what goes on behind a value ("· last synced"), or that there is nothing: the data decides whether it is there.
      if (src.slice(Math.max(0, m.index - 300), m.index).includes(".map((") || /^\s*(·|(No|None|Nothing)\b)/.test(m[1])) continue;
      if (/(\?|:|&&|\|\|)$/.test(src.slice(Math.max(0, m.index - 80), m.index).replace(/[\s(]/g, ""))) continue;
      const text = m[1].replace(/\s+/g, " ").trim();
      if (/[A-Za-z]/.test(text)) fixed.add(text);
    }
    for (const m of src.matchAll(/\b(?:label|title|description|action)="([^"]+)"/g))
      if (!src.slice(Math.max(0, m.index - 300), m.index).includes(".map((")) fixed.add(m[1]);
  }
}
for (const value of values) fixed.delete(value);

const overlap = (a, b) => {
  const w = Math.min(a.x + a.w, b.x + b.w) - Math.max(a.x, b.x);
  const h = Math.min(a.y + a.h, b.y + b.h) - Math.max(a.y, b.y);
  return w > 0 && h > 0 ? (w * h) / Math.min(a.w * a.h, b.w * b.h) : 0;
};
/** How far a text went to the side. The web font is a little wider than its stand-in: then its middle or its right edge may be what stays. */
const sideways = (a, b) => {
  const [left, wider] = [a.x - b.x, a.w - b.w];
  return Math.min(...(Math.abs(wider) <= b.w / 10 ? [left, left + wider / 2, left + wider] : [left]).map(Math.abs));
};
const unmoved = (a, b) => a.tag === b.tag && a.x === b.x && a.y === b.y && a.text === b.text;
const say = (item) => `"${item.text || item.label || item.tag}" ${item.w}x${item.h}@${item.x},${item.y}`;
/** What can be found again in another frame: a text or control that is there once. */
const once = (items) => {
  const groups = Map.groupBy(
    // The words of a placeholder (SentenceSkeleton) are not the page's.
    items.filter((item) => !item.skeleton && (item.text || item.label)),
    (item) => `${item.control ? item.tag : ""}:${(item.label || item.text).replace(/\d+/g, "#")}`,
  );
  return new Map([...groups].filter(([, same]) => same.length === 1).map(([key, [item]]) => [key, item]));
};

/** Every frame of `frames` against the last one. */
function judge(frames, shifts, since, way, page) {
  const result = { moved: 0, missing: 0, stray: 0, steps: 0, cls: 0, blank: 0, placeholder: 0, hidden: 0, notes: [] };
  // A dialog that opens is what loads then; the page under it stands still, or goes on with what it did (a terminal that connects again).
  if (way === "act" && frames.at(-1)?.view.dialogs) {
    frames = frames.map((frame) => ({ ...frame, items: frame.items.filter((item) => item.dialog) }));
    shifts = shifts.filter((shift) => shift.dialog);
  }
  // An answer to what was done there (a refusal, one more field) is a new state of it: only loading must hold still.
  if (way === "act" && !frames.some((frame) => frame.items.some((item) => item.skeleton))) shifts = [];
  const loaded = frames.at(-1);
  if (!loaded) return { ...result, notes: ["nothing was drawn"] };
  // Another tab chosen on the way is another state only where somebody chose it.
  const viewOf = ({ view }) => JSON.stringify(way === "act" ? view : { ...view, tab: "" });
  const same = viewOf(loaded);
  // What someone does on the way (a step of a dialog) moves things too: there only frames with a placeholder count.
  const mine = frames.filter(
    (frame) =>
      viewOf(frame) === same &&
      (way !== "act" || frame === loaded || frame.items.some((item) => item.skeleton)),
  );
  // The page: the account in the sidebar comes at its own place, and on a page with little on it would be a large share.
  const main = loaded.items.some((item) => item.page || item.dialog);
  const counted = loaded.items.filter((item) => (!main || item.page || item.dialog)).filter((item) => !item.small && (item.text || !item.control));
  const [there, notes] = [once(loaded.items), new Map()];
  const note = (kind, size, text) => {
    if (!notes.has(kind) || notes.get(kind).size < size) notes.set(kind, { size, text });
  };
  // On a first visit placeholders make room for what comes, whose length nobody knew. What nobody may see there is one
  // placeholder after another with nothing come in between.
  const said = (frame) => JSON.stringify(frame.items.flatMap((item) => (item.skeleton || !item.text ? [] : [item.text])));
  const first = way === "open" || /-down$/.test(page);
  // The browser draws a page's HTML as it reads it: a frame that only gets more is no state of its own, nor is one that stops
  // in the middle of an element. No longer than the quickest slow answer (delayOf), or it is a page that waits.
  const stays = (item, next) => next.items.some((one) => unmoved(one, item));
  const halfRead = (frame, next) =>
    next && frame.reading && next.t - frame.t < 400 && frame.items.every((item, i) => frame.partly.includes(i) || stays(item, next));
  // What such an element did when the rest of it came.
  shifts = shifts.filter((shift) => {
    const index = mine.findLastIndex((frame) => frame.t <= shift.t);
    const last = mine[index - 1];
    return !(last && halfRead(last, mine[index]) && (shift.partly || last.items.some((item) => !stays(item, mine[index]))));
  });
  let before;
  mine.forEach((frame, index) => {
    const lasts = (mine[index + 1]?.t ?? frame.t) - frame.t;
    const placeholders = frame.items.filter((item) => item.skeleton);
    if (placeholders.length) result.placeholder += lasts;
    if (!frame.items.some((item) => item.page) && loaded.items.some((item) => item.page)) {
      result.blank += lasts;
      return;
    }
    // A frame or two between two states is not seen; what stays 50 ms is.
    if (frame === loaded || lasts < 50) return;
    if (halfRead(frame, mine[index + 1])) return;
    const at = `, ${Math.round(frame.t - since)} ms in, for ${Math.round(lasts)} ms`;
    let top;
    for (const [key, item] of once(frame.items)) {
      const now = there.get(key);
      const by = now ? Math.max(sideways(now, item), Math.abs(now.y - item.y)) : 0;
      if (by > result.moved) result.moved = by;
      if (by > 2 && (!top || item.y < top.y)) top = item;
      if (by > 2) note("moved", by, `${say(item)} moves to ${now.x},${now.y}${at}; the first that moves is ${say(top)}`);
    }
    const missing = counted.filter((item) => !frame.items.some((one) => overlap(one, item) > 0.3));
    const share = counted.length ? Math.round((missing.length / counted.length) * 100) : 0;
    result.missing = Math.max(result.missing, share);
    if (share > 5) note("missing", share, `${share}% of the page not there yet: ${missing.slice(0, 4).map(say).join(", ")}${at}`
        + (share > 50 ? `; there is ${frame.items.filter((item) => item.page).slice(0, 4).map(say).join(", ")}` : ""));
    const stray = placeholders.filter((item) => item.w >= 10 && !item.kept && !loaded.items.some((one) => overlap(one, item) > 0.3));
    result.stray = Math.max(result.stray, stray.length);
    if (stray.length) note("stray", stray.length, `${stray.length} placeholders where nothing loads: ${stray.slice(0, 3).map(say).join(", ")}`);
    const covered = loaded.items.filter(
      (item) =>
        fixed.has(item.text) &&
        placeholders.some((one) => !one.kept && overlap(one, item) > 0.5) &&
        !frame.items.some((one) => one.text === item.text && overlap(one, item) > 0.3),
    );
    result.hidden = Math.max(result.hidden, covered.length);
    if (covered.length) note("hidden", covered.length, `fixed text as a placeholder: ${covered.slice(0, 5).map((item) => `"${item.text}"`).join(", ")}`);
    if (before && !(first && said(before) !== said(frame))) {
      const fresh = placeholders.filter((item) => item.w >= 10 && !before.items.some((one) => overlap(one, item) > 0.3));
      if (fresh.length) {
        result.steps++;
        note("steps", fresh.length, `another placeholder after ${Math.round(frame.t - since)} ms: ${fresh.slice(0, 3).map(say).join(", ")}`);
      }
    }
    before = frame;
  });
  const drawn = mine.find((frame) => frame.items.some((item) => item.page))?.t ?? since;
  for (const shift of shifts.filter((one) => one.t >= drawn)) {
    result.cls += shift.value;
    if (shift.value > 0.0005) note("cls", shift.value, `shift ${shift.value.toFixed(4)}: ${shift.nodes[0]}`);
  }
  result.cls = Number(result.cls.toFixed(4));
  result.notes = [...notes.values()].map(({ text }) => text);
  return result;
}

/** Why a page fails; nothing when it does not. */
function faults(way, r) {
  // Reads that fail are asked again: nothing about the page is known, but it must not jump when it says so.
  const down = /-down$/.test(r.page);
  // A browser that was never here cannot know how long a list is, or that it is empty: only what nobody needs to know counts.
  const first = way === "open" || down;
  return [
    !first && r.moved > 2 && `moved ${r.moved}px`,
    !first && r.missing > 10 && `missing ${r.missing}%`,
    !first && r.stray > 2 && `stray ${r.stray}`,
    !first && r.hidden > 0 && `fixed text hidden ${r.hidden}`,
    r.steps > 0 && `${r.steps + 1} placeholders in a row`,
    // What web.dev calls good, for a list as long as nobody could know.
    r.cls >= (first ? 0.1 : 0.001) && `shift ${r.cls}`,
    way === "back" && !down && r.placeholder > 50 && `placeholder on a known page ${Math.round(r.placeholder)}ms`,
    r.failed && r.failed,
  ].filter(Boolean);
}

// ---- the run ---------------------------------------------------------------------------------------------------------------------

const server = spawn("node", ["node_modules/next/dist/bin/next", "start", "-p", `${appPort}`, "-H", "127.0.0.1"], {
  cwd: join(root, app),
  env: {
    ...process.env,
    NEXT_TELEMETRY_DISABLED: "1",
    ...(app === "admin"
      ? {
          ADMIN_ORIGIN: origin,
          ADMIN_PAPERBOAT_SERVER_URL: `http://127.0.0.1:${stubPort}`,
          STATUS_API_URL: `http://127.0.0.1:${stubPort}`,
          STATUS_ADMIN_TOKEN: "fixture",
        }
      : { PAPERBOAT_SERVER_URL: `http://127.0.0.1:${stubPort}`, WORKOS_REDIRECT_URI: `${origin}/auth/callback` }),
  },
  stdio: ["ignore", "ignore", "inherit"],
});
process.on("exit", () => server.kill());
await up(origin);
// Scrollbars take room, as in Chrome on Windows and Linux: a page that grows past the window must not move for it.
const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM, ignoreDefaultArgs: ["--hide-scrollbars"] });
const results = [];
// The server's first page takes as long as it takes to start: not one of the measured ones.
{
  const tab = await browser.newPage();
  await tab.goto(origin + (app === "admin" ? "/releases" : "/access/tokens/new"), { waitUntil: "networkidle" }).catch(() => {});
  await tab.close();
}

async function visit(page, look) {
  const [scheme, width] = [look.split("-")[0], Number(look.split("-")[1])];
  const context = await browser.newContext({
    viewport: { width, height: width > 600 ? 900 : 780 },
    ...(width < 600 && { hasTouch: true, isMobile: true }),
    colorScheme: scheme,
    reducedMotion: "reduce",
    timezoneId: "UTC",
    locale: "en-US",
  });
  context.setDefaultTimeout(15_000);
  let slow = false;
  const cookies = (all) =>
    context.addCookies(Object.entries(all).flatMap(([name, value]) => (value ? [{ name, value, url: origin }] : [])));
  const slowly = async (on) => {
    slow = on;
    if (app === "console") on ? await cookies({ "pb-slow": "1" }) : await context.clearCookies({ name: "pb-slow" });
  };
  await cookies(page.cookies);
  await prepare(context, page);
  if (app === "admin")
    await context.route("**/api/**", async (route) => {
      if (slow) await wait(delayOf(new URL(route.request().url()).pathname));
      await route.fallback().catch(() => {});
    });
  await context.addInitScript(record);
  const tab = await context.newPage();
  const now = () => tab.evaluate(() => performance.now());
  // Asked and not answered yet; a wait for changes (presence) is not an answer the page needs.
  const asked = new Set();
  tab.on("request", (request) => /machines\/events/.test(request.url()) || asked.add(request));
  for (const over of ["requestfinished", "requestfailed"]) tab.on(over, (request) => asked.delete(request));
  const said = [];
  tab.on("pageerror", (error) => said.push(`error: ${String(error).slice(0, 200)}`));
  /** Until something was drawn after `since` (in the page too, not only beside it: it waits unseen for its server), everything asked for has come, and nothing has changed for a moment. */
  const settled = async (since = 0) => {
    for (let quiet = 0, tries = 0; quiet < 3 && tries < 120; tries++) {
      await wait(100);
      const still = await tab
        .evaluate((since) => {
          const last = window.__frames?.at(-1);
          // The page left behind by a click stays in the document, not displayed.
          const drawn = ![...document.querySelectorAll("main")].some((el) => el.checkVisibility()) || last?.items.some((item) => item.page || item.dialog);
          return drawn && last && last.t > since && performance.now() - last.t > 250 && !last.items.some((item) => item.skeleton);
        }, since)
        .catch(() => false);
      quiet = still && !asked.size ? quiet + 1 : 0;
    }
  };
  const picture = (way, state) =>
    process.env.PICTURES && tab.screenshot({ path: join(out, "pictures", `${page.name}-${look}-${way}-${state}.png`) }).catch(() => {});
  const measure = async (way, go) => {
    let failed;
    const since = way === "open" || way === "again" ? 0 : await now();
    const early = process.env.PICTURES && wait(350).then(() => picture(way, "loading"));
    try {
      await go();
    } catch (error) {
      failed = `step failed: ${String(error.message).split("\n")[0].slice(0, 120)}`;
    }
    await early;
    await settled(since);
    await picture(way, "loaded");
    const { frames, shifts } = await tab.evaluate(
      ([from, act]) => {
        const start = Math.max(from, (act && window.__acted) || 0);
        return {
          frames: window.__frames.filter((frame) => frame.t >= start),
          shifts: window.__shifts.filter((shift) => shift.t >= start),
        };
      },
      [since, way === "act"],
    );
    const result = { page: page.name, path: page.path, look, way, ...judge(frames, shifts, since, way, page.name), ...(failed && { failed }) };
    if (frames.at(-1)?.items.some((item) => item.skeleton)) {
      result.failed ??= "still loading after 12 s";
      result.notes.push(`not answered: ${[...asked].map((request) => new URL(request.url()).pathname).join(", ") || "nothing"}`, ...said);
    }
    if (await tab.evaluate(() => [...document.querySelectorAll("main")].some((el) => el.checkVisibility()) && !window.__frames.at(-1)?.items.some((item) => item.page || item.dialog)))
      result.failed ??= "nothing of the page to see after 12 s";
    result.faults = faults(way, result);
    results.push(result);
  };
  try {
    if (page.act) {
      // Once at full speed, so that its lists know their length; then again, slowly.
      await tab.goto(origin + page.path);
      await settled();
      const unready = await page.act(tab).then(() => "", (error) => String(error.message).split("\n")[0].slice(0, 120));
      // Drawn after the last click: what stood there before it is not what was opened.
      await settled(await tab.evaluate(() => window.__acted ?? 0));
      await tab.goto("about:blank"); // an address with a # would not load again
      await tab.goto(origin + page.path);
      await settled();
      await slowly(true);
      await measure("act", () => page.act(tab));
      if (unready) results.at(-1).notes.push(`its first opening failed, so no length was known: ${unready}`);
    } else {
      await slowly(true);
      await measure("open", () => tab.goto(origin + page.path, { waitUntil: "commit" }));
      await measure("again", () => tab.goto(origin + page.path, { waitUntil: "commit" }));
      // From a page that asks for little, whose links are fetched ahead as the sidebar's are.
      const from = app === "admin" ? "/releases" : "/access/tokens/new";
      if (page.path !== from) {
        await slowly(false);
        await tab.goto(origin + from);
        await settled();
        await tab.evaluate((to) => window.next.router.prefetch(to), page.path);
        await wait(250);
        await slowly(true);
        await measure("click", () => tab.evaluate((to) => window.next.router.push(to), page.path));
        await tab.evaluate((to) => window.next.router.push(to), from);
        await tab.waitForURL(origin + from);
        await settled();
        await measure("back", () => tab.goBack());
        // To another workspace and back: the page starts again, and must stand as it is there.
        if (app === "console" && /^(tunnels|terminals|files|usage|billing|access|logs|environment-vaults)$/.test(page.name)) {
          const pick = async (name) => {
            await tab.locator("header [data-slot=popover-trigger]").first().click();
            await tab.getByRole("option", { name }).first().click();
          };
          await pick("Acme");
          await settled(await now());
          await measure("switch", () => pick("Personal"));
        }
      }
    }
  } catch (error) {
    const failed = String(error.message).split("\n")[0].slice(0, 160);
    results.push({ page: page.name, path: page.path, look, way: "-", ...judge([], [], 0, "-", page.name), failed, faults: [failed] });
  }
  await context.close();
}

// One page per core: more of them wait for each other, and frames stand that an ordinary computer never shows.
// Pages that put the fixture in a state of their own go last, one at a time.
const jobs = looks.flatMap((look) => pages.map((page) => ({ page, look })));
const alone = jobs.filter(({ page }) => page.before);
const together = jobs.filter(({ page }) => !page.before);
const started = Date.now();
await Promise.all(
  Array.from({ length: Number(process.env.WORKERS ?? availableParallelism()) }, async () => {
    for (let job; (job = together.shift()); ) await visit(job.page, job.look);
  }),
);
for (const { page, look } of alone) {
  page.before();
  await visit(page, look);
}
await browser.close();

results.sort((a, b) => a.page.localeCompare(b.page) || a.look.localeCompare(b.look));
writeFileSync(join(out, "results.json"), JSON.stringify(results));
const bad = results.filter((r) => r.faults.length);
const table = [
  `${app}: ${results.length} loads of ${pages.length} pages in ${Math.round((Date.now() - started) / 1000)} s, ${bad.length} not like the loaded page.`,
  "",
  "| page | look | way | moved px | not there % | stray | steps | shift | blank ms | placeholder ms | why |",
  "|---|---|---|---|---|---|---|---|---|---|---|",
  ...results.map(
    (r) =>
      `| ${r.page} | ${r.look} | ${r.way} | ${r.moved} | ${r.missing} | ${r.stray} | ${r.steps} | ${r.cls} | ${Math.round(r.blank)} | ${Math.round(r.placeholder)} | ${r.faults.join(", ")} |`,
  ),
].join("\n");
writeFileSync(join(out, "summary.md"), `${table}\n`);
console.log(table.split("\n")[0]);
for (const r of bad) {
  console.log(`FAIL  ${r.page}  ${r.look}  ${r.way}  ${r.path}: ${r.faults.join(", ")}`);
  for (const text of r.notes) console.log(`        ${text}`);
}
process.exit(bad.length && !process.env.REPORT ? 1 : 0);
