// Local demo data for the page: 90 days of uptime, incidents in three months, upcoming maintenance and fresh passing
// reports, printed as SQL. From status/:
//   node --import ./test/sockets.ts tools/demo-seed.mjs [degraded | open | fresh] > seed.sql
//   npx wrangler d1 execute paperboat-status-dev --config wrangler.local.jsonc --local --file seed.sql
import base from "../config/components.ts"
import { withNodes } from "../lib/nodes.ts"
// the demo's managed nodes, as the server's inventory would list them
const nodes = ["europe", "india", "us"].flatMap((id) =>
  ["relay", "edge"].map((role) => ({
    id,
    role,
    region: id,
    region_name: id, // as a region installed with a node is named
    name: "",
    host: `${id}.node.example.test`,
    tcp_port: 443,
  })),
)
const catalog = withNodes(base, nodes)
const now = Date.now(),
  DAY = 86_400_000,
  q = (s) => `'${String(s).replace(/'/g, "''")}'`
const out = [`INSERT OR REPLACE INTO kv (k, v) VALUES ('nodes', ${q(JSON.stringify(nodes))});`]
let n = 7
const rnd = () => (n = (n * 1103515245 + 12345) % 2147483648) / 2147483648
const fresh = process.argv.includes("fresh") // a new deployment: only today has data
const counted = catalog.components
  .filter((c) => !c.admin)
  .flatMap((c) => [c.id, ...new Set(c.units.filter((u) => u.host).map((u) => `${c.id}:region:${u.host.region}`))])
for (const id of counted) {
  for (let i = fresh ? 0 : 89; i >= 0; i--) {
    const day = new Date(now - i * DAY).toISOString().slice(0, 10)
    const r = rnd()
    const down = !fresh && r > 0.985 ? 25 : 0,
      degraded = !fresh && r > 0.93 && r <= 0.985 ? 18 : 0,
      delayed = !fresh && r < 0.01 ? 40 : 0,
      minutes = fresh ? 700 : 1440
    out.push(
      `INSERT INTO uptime_day (component, day, up, degraded, down, delayed) VALUES (${q(id)}, ${q(day)}, ${minutes - down - degraded - delayed}, ${degraded}, ${down}, ${delayed});`,
    )
  }
}
const inc = (id, title, status, comps, daysAgo, hours, updates) => {
  const created = now - daysAgo * DAY,
    resolved = status === "resolved" ? created + hours * 3600_000 : null
  out.push(
    `INSERT INTO incidents (id, title, status, components, created, updated, resolved) VALUES (${q(id)}, ${q(title)}, ${q(status)}, ${q(JSON.stringify(comps))}, ${created}, ${created + hours * 3600_000}, ${resolved ?? "NULL"});`,
  )
  updates.forEach(([st, body, offsetMin], k) =>
    out.push(
      `INSERT INTO incident_updates (id, incident_id, status, body, ts) VALUES (${q(`${id}-${k}`)}, ${q(id)}, ${q(st)}, ${q(body)}, ${created + offsetMin * 60_000});`,
    ),
  )
}
inc("inc-a", "Elevated sign-in errors", "resolved", ["api"], 3, 1.2, [
  [
    "investigating",
    "Some people see an error when signing in. Machines that are already connected are not affected.",
    0,
  ],
  ["identified", "A database failover caused the errors. We are moving traffic back.", 25],
  [
    "resolved",
    "Sign-in is back to normal. The window was 14:03 to 15:15; about 4% of sign-ins failed at the peak.",
    72,
  ],
])
inc("inc-b", "Relay in Europe slow to accept connections", "resolved", ["relays"], 21, 3, [
  ["investigating", "Machines that cannot connect directly may take longer to connect.", 0],
  ["monitoring", "We shifted load to the second relay and are watching latency.", 90],
  ["resolved", "Latency is back to normal. Direct connections were never affected.", 180],
])
inc("inc-c", "Temporary tunnels returned errors for some tunnels", "resolved", ["edges"], 47, 2, [
  ["investigating", "Some tunnel URLs return a 502 error.", 0],
  ["identified", "One edge was out of memory. We restarted it.", 40],
  ["resolved", "Tunnels are working again.", 120],
])
if (process.argv[2] === "open")
  inc("inc-open", "The console is slower than usual", "monitoring", ["console"], 0.04, 1, [
    ["investigating", "Pages in the console load slower than usual. Everything still works.", 0],
    ["monitoring", "We have added capacity and are watching the recovery.", 30],
  ])
out.push(
  `INSERT INTO maintenance (id, title, body, components, starts, ends, created) VALUES ('m1', 'Relay upgrade', 'Machines that need a relay may reconnect once. Direct connections are not affected.', ${q(JSON.stringify(["relays"]))}, ${now + 2 * DAY}, ${now + 2 * DAY + 2 * 3600_000}, ${now});`,
)
for (let i = 5; i >= 0; i--)
  for (const v of catalog.vantages) {
    const results = Object.fromEntries(
      catalog.components
        .flatMap((c) => c.units)
        .filter((u) => u.vantage === v)
        .map((u) => [u.id, [process.argv[2] === "degraded" && u.id === "relay:europe" ? 0 : 1, 120]]),
    )
    const ts = now - i * 60_000 - 5000
    out.push(
      `INSERT OR REPLACE INTO reports (vantage, bucket, ts, probe_ts, net_ok, build, results) VALUES (${q(v)}, ${Math.floor(ts / 60000) * 60000}, ${ts}, ${ts}, 1, 'seed', ${q(JSON.stringify(results))});`,
    )
  }
console.log(out.join("\n"))
