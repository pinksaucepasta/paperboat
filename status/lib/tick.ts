import { alertChanges } from "./alerts.ts"
import { refreshDevices, refreshNodes } from "./nodes.ts"
import { cloudflareReport } from "./probe.ts"
import { buildSnapshot, evaluate, saveReport, type Change } from "./store.ts"
import { deliverDue } from "./webhook.ts"
import type { Env } from "./types.ts"

/**
 * One cron minute: the cron Worker's own vantage point reports (an error there is logged and must not stop the decision),
 * then every unit is decided again and the snapshot rebuilt. The cron Worker and the local dev Worker both call this.
 */
export async function tick(env: Env, now = Date.now()): Promise<void> {
  await refreshDevices(env) // the probe devices are the PROBE_KEYS names
  await refreshNodes(env) // the relay and edge units are the server's managed nodes; never throws
  if (env.NET_CHECK_URL) { // a deployment without NET_CHECK_URL (the staging drill) has no cron vantage point
    try {
      const own = await cloudflareReport(env)
      await saveReport(env.DB, own.vantage, now, own.probeTs, own.netOk, own.build, own.results)
    } catch (e) {
      console.error("status cron vantage", e instanceof Error ? e.message : e)
    }
  }
  const changes: Change[] = []
  await evaluate(env.DB, now, changes) // if this throws the cron run fails visibly and the page goes 'delayed' by itself; nothing refreshes `at`
  try { await alertChanges(env, changes, now) } catch (e) { console.error("status state alerts", e instanceof Error ? e.message : e) } // before the snapshot: the state change is already committed, a failing snapshot must not lose its mail
  await buildSnapshot(env.DB, now)
  try { await deliverDue(env, now) } catch (e) { console.error("status webhook retries", e instanceof Error ? e.message : e) }
}
