import { alertChanges } from "./alerts.ts"
import { refreshDevices, refreshNodes } from "./nodes.ts"
import { cloudflareReport } from "./probe.ts"
import { armReporting, failureOver, reportFailure } from "./report.ts"
import { buildSnapshot, evaluate, saveReport, type Change } from "./store.ts"
import { deliverDue } from "./webhook.ts"
import type { Env } from "./types.ts"

/**
 * One cron minute: the cron Worker's own vantage point reports (an error there is logged and must not stop the decision),
 * then every unit is decided again and the snapshot rebuilt. The cron Worker and the local dev Worker both call this.
 */
export async function tick(env: Env, now = Date.now()): Promise<void> {
  armReporting(env)
  await refreshDevices(env) // the probe devices are the PROBE_KEYS names
  await refreshNodes(env) // the relay and edge units are the server's managed nodes; never throws
  if (env.NET_CHECK_URL) { // a deployment without NET_CHECK_URL (the staging drill) has no cron vantage point
    try {
      const own = await cloudflareReport(env)
      await saveReport(env.DB, own.vantage, now, own.probeTs, own.netOk, own.build, own.results)
      await failureOver("status-cron-vantage")
    } catch (e) {
      console.error("status cron vantage", e instanceof Error ? e.message : e)
      await reportFailure("status-cron-vantage", e)
    }
  }
  const changes: Change[] = []
  try { await evaluate(env.DB, now, changes) } catch (e) { await reportFailure("status-evaluate", e); throw e } // the cron run still fails visibly and the page goes 'delayed' by itself; nothing refreshes `at`
  await failureOver("status-evaluate")
  try { await alertChanges(env, changes, now); await failureOver("status-state-alerts") } catch (e) { console.error("status state alerts", e instanceof Error ? e.message : e); await reportFailure("status-state-alerts", e) } // before the snapshot: the state change is already committed, a failing snapshot must not lose its mail
  await buildSnapshot(env.DB, now)
  try { await deliverDue(env, now); await failureOver("status-webhooks") } catch (e) { console.error("status webhook retries", e instanceof Error ? e.message : e); await reportFailure("status-webhooks", e) }
}
