// Removes machines of the stored console session's account by exact id (the rig's own throwaway machines).
// usage: ORIGIN=<console origin> STATE=<storage state> [PW_MODULE=<playwright-core index.mjs>] node remove_machines.mjs ID...
const { request } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN
const context = await request.newContext({ storageState: process.env.STATE })
let failed = 0
for (const id of process.argv.slice(2)) {
  const answer = await context.delete(`${origin}/api/v1/machines/${encodeURIComponent(id)}`, {
    headers: { origin, "idempotency-key": crypto.randomUUID() },
    timeout: 60000,
  })
  const gone = answer.ok() || answer.status() === 404
  console.log(`${id} ${gone ? "removed" : "NOT removed: HTTP " + answer.status()}`)
  if (!gone) failed++
}
await context.dispose()
process.exit(failed ? 1 : 0)
