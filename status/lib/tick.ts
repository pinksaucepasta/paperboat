import { refreshErrors, runHub } from "./hub.ts"
import { loadInventory, refreshDevices, refreshNodes, withNodes } from "./nodes.ts"
import { deliverMails } from "./mail.ts"
import { cloudflareReport } from "./probe.ts"
import { armReporting, failureOver, knownFailures, reportFailure } from "./report.ts"
import { buildSnapshot, catalog, evaluate, minute, saveReport } from "./store.ts"
import { deliverDue } from "./webhook.ts"
import type { Env } from "./types.ts"

const SITES = ["status-node-inventory", "status-node-row", "status-device-list", "status-cron-vantage", "status-evaluate", "status-hub", "status-errors", "status-webhooks", "status-mail"]

/** One part of the run that may fail without stopping the rest: said in the log and to the error tracker once per streak. */
async function part(site: string, run: () => Promise<void>): Promise<void> {
  try { await run(); await failureOver(site) } catch (e) {
    console.error(site, e instanceof Error ? e.message : e)
    await reportFailure(site, e)
  }
}

/**
 * One cron minute: the cron Worker's own vantage point reports (an error there is logged and must not stop the decision),
 * then every unit is decided again, the problems follow (lib/hub.ts) and the snapshot is rebuilt. The cron Worker and the local dev Worker
 * both call this. The free plan gives a run little CPU time and most of it goes to calls to the database, so what is read once is handed on.
 */
export async function tick(env: Env, now = Date.now()): Promise<void> {
  armReporting(env)
  const before = await loadInventory(env.DB)
  knownFailures(new Set([...before.stored.keys()].filter((k) => k.startsWith("failing:")).map((k) => k.slice(8))), SITES)
  const devices = (await refreshDevices(env, before.stored.get("devices"))) ?? before.devices // the probe devices are the PROBE_KEYS names
  const { nodes, quiet } = (await refreshNodes(env, now, before.stored.get("nodes"))) ?? { nodes: before.nodes, quiet: new Set<string>() } // the relay and edge units are the server's managed nodes; never throws
  const cat = withNodes(catalog, nodes, devices)
  if (env.NET_CHECK_URL) await part("status-cron-vantage", async () => { // a deployment without NET_CHECK_URL (the staging drill) has no cron vantage point
    const own = await cloudflareReport(env, { cat, nodes, quiet })
    await saveReport(env.DB, own.vantage, now, own.probeTs, own.netOk, own.build, own.results)
  })
  if ((minute(now) / 60_000) % 5 === 0) await part("status-errors", () => refreshErrors(env, now))
  let done: Awaited<ReturnType<typeof evaluate>>
  try { done = await evaluate(env.DB, now, cat) } catch (e) { await reportFailure("status-evaluate", e); throw e } // the cron run still fails visibly and the page goes 'delayed' by itself; nothing refreshes `at`
  await failureOver("status-evaluate")
  await part("status-hub", () => runHub(env, cat, done.decided, done.heard, now)) // before the snapshot: a failing snapshot must not lose its mail
  await buildSnapshot(env.DB, now, Date.now(), cat)
  await part("status-mail", () => deliverMails(env, now)) // before the webhooks, which may use up the run's calls: a webhook sent twice has the same id
  await part("status-webhooks", () => deliverDue(env, now))
}
