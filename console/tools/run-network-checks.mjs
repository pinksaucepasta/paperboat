// Runs the Network browser checks against the stub control plane (network-stub.mjs) and the console from this checkout.
//   PW_CHROMIUM=<chrome> [PW_MODULE=<playwright-core index.mjs>] node tools/run-network-checks.mjs
// check-regions.mjs starts its own stub and console (tools/ci/job.sh runs it after this); check-flow-state.mjs needs flow-state-mock.mjs: by hand.
// Prints PASS/FAIL per step of every check and a summary; exits 1 when a check failed.
import { spawn } from "node:child_process"
import { mkdtempSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { fileURLToPath } from "node:url"
import { startNetworkStub } from "./network-stub.mjs"

const chrome = process.env.PW_CHROMIUM ?? process.env.CHROME
if (!chrome) throw new Error("PW_CHROMIUM is required; see the header of run-network-checks.mjs")
const here = (name) => fileURLToPath(new URL(name, import.meta.url))
const { origin, stop } = await startNetworkStub()
const state = join(mkdtempSync(join(tmpdir(), "network-checks-")), "state.json")
const host = new URL(origin).hostname
const cookie = (name, value) => ({
  name,
  value,
  domain: host,
  path: "/",
  expires: -1,
  httpOnly: false,
  secure: false,
  sameSite: "Lax",
})
writeFileSync(
  state,
  JSON.stringify({ cookies: [cookie("pb-dev-session", "stub"), cookie("pb-workspace", "personal")], origins: [] }),
)
const env = {
  ...process.env,
  ORIGIN: origin,
  CONSOLE_ORIGIN: origin,
  CHROME: chrome,
  PW_CHROMIUM: chrome,
  STATE: state,
  REGION: "home-lab",
  WARM: "1", // check-skeletons: as a returning visitor, whose lists remember their row counts
}

// The dev server compiles a route on its first visit, which can outlast a check's own timeout: visit them first.
const headers = { cookie: "pb-dev-session=stub; pb-workspace=personal" }
for (const route of [
  "/",
  "/network/domains",
  "/network/regions",
  "/network/regions/home-lab",
  "/machines/m1",
  "/terminals",
  "/environment",
  "/environment/settings",
  "/access",
  "/account",
  "/domains",
  "/recordings",
])
  await fetch(origin + route, { headers }).catch(() => {})

const checks = [
  ["check-edge-switch", ["check-edge-switch.mjs"]],
  ["check-services", ["check-services.mjs"]],
  ["check-sessions", ["check-sessions.mjs"]],
  ["check-layout", ["check-layout.mjs"]],
  ["check-network-latency", ["run-console-check.mjs", "check-network-latency.js", "/machines/m1"]],
  [
    "check-skeletons (Machines, Services, a machine, Network tabs and a region)",
    [
      "check-skeletons.mjs",
      "/",
      "/?tab=services",
      "/machines/m1",
      "/network/domains",
      "/network/regions",
      "/network/regions/home-lab",
    ],
  ],
]
// ONLY=<regex> runs just the checks whose name matches (VIEWPORT and SCHEME reach check-skeletons).
const selected = checks.filter(([name]) => !process.env.ONLY || new RegExp(process.env.ONLY).test(name))
const results = []
try {
  for (const [name, [script, ...args]] of selected) {
    console.log(`\n=== ${name}`)
    // Not spawnSync: the stub runs in this process and must keep answering while the check runs.
    const code = await new Promise((resolve) =>
      spawn("node", [here(script), ...args.map((a) => (a.endsWith(".js") ? here(a) : a))], {
        env,
        stdio: "inherit",
      }).on("exit", resolve),
    )
    results.push([name, code === 0])
  }
} finally {
  stop()
}
console.log("\n" + results.map(([name, ok]) => `${ok ? "PASS" : "FAIL"}  ${name}`).join("\n"))
process.exit(results.every(([, ok]) => ok) ? 0 : 1)
