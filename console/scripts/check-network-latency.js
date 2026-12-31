// Browser check of network latency. Paste into the console of a signed-in tab on a machine's page
// (/machines/<id>). Reads the machine's measured latency from the API and compares it with the
// Network section: every edge and relay time the API returns must be on the page, and the page
// must show no time the API did not return (no sample data). Prints one row per check.
;(async () => {
  const id = location.pathname.match(/\/machines\/([^/]+)/)?.[1]
  const workspace = document.cookie.match(/pb-workspace=([^;]+)/)?.[1] ?? "personal"
  const steps = []
  const check = (step, ok, detail) => steps.push({ step, ok, detail })
  if (!id) return console.table([{ step: "on a machine page", ok: false, detail: location.pathname }])
  const response = await fetch(`/api/v1/machines/${id}/network-latency?workspace=${encodeURIComponent(workspace)}`)
  check("latency endpoint answers", response.ok, `HTTP ${response.status}`)
  const data = response.ok ? (await response.json()).data : { items: [] }
  const items = data.items
  const heading = [...document.querySelectorAll("h2")].find((h) => h.innerText.trim() === "Network")
  const section = heading?.closest("section")
  check("Network section is on the page", Boolean(section), "")
  const shown = [...(section?.innerText.matchAll(/(\d+)\s*ms/g) ?? [])].map((m) => Number(m[1])).sort((a, b) => a - b)
  const reported = items.flatMap((item) => item.rtt_ms ?? []).sort((a, b) => a - b)
  check(
    "every reported time is shown",
    reported.every((ms) => shown.includes(ms)),
    `API ${reported}, page ${shown}`,
  )
  check("no time is shown that was not reported", shown.length === reported.length, `API ${reported}, page ${shown}`)
  check(
    "relays say so when none reported",
    items.some((i) => i.role === "relay") ||
      Boolean(data.relays_silent_since) ||
      /No relay times|No relay is ready|measures relays once/.test(section?.innerText ?? ""),
    "",
  )
  check(
    "operator nodes are not labelled self-hosted",
    !/Self-hosted/.test(section?.innerText ?? "") && items.every((item) => !item.self_hosted),
    JSON.stringify(items.map((item) => item.self_hosted)),
  )
  console.table(steps)
  return steps
})()
