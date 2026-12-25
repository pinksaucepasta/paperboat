// /incidents/<id>: the Worker serves this page for any id (404 status for an unknown one); the incident itself comes from the page API.
import type { Payload } from "./model.ts"
import { renderIncident } from "./render.ts"

const root = document.getElementById("incident-view")!
const id = location.pathname.split("/").filter(Boolean)[1] ?? ""
async function draw() {
  let p: Payload | null = null
  try {
    const res = await fetch("/api/page", { cache: "no-store", signal: AbortSignal.timeout(10_000) })
    p = res.ok ? ((await res.json()) as Payload) : null
  } catch {
    /* shown as unavailable */
  }
  renderIncident(root, p, id)
}
void draw()
setInterval(draw, 30_000)
