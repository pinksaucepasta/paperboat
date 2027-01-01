// The status page's components. The PUBLIC page is decided only from the Worker's own outside checks (vantage "cloudflare": HTTPS fetches
// of the CHECKS targets, a TCP connect to every managed node), as other companies' pages are. The probe device ("device", tools/probe/device)
// feeds the `admin` components: the admin view and our alerts, never the public page. Every probe device runs every check: "@device" is replaced
// by one set of units per registered device (a name in the PROBE_KEYS secret, lib/nodes.ts), so each device's results stay its own. "line": fed by a canary
// step; its problem comes from the canary's own alert line (which has the real time and error), not from this unit.
export default {
  vantages: ["cloudflare"],
  components: [
    {
      id: "api",
      name: "API and sign-in",
      note: "New connections and sign-in. Connected machines keep working.",
      units: [
        { id: "api_health", name: "Service ready", vantage: "cloudflare", slowMs: 3000 },
        { id: "api_read", name: "Public read", vantage: "cloudflare", slowMs: 3000 },
      ],
    },
    {
      id: "relays",
      name: "Relays",
      note: "Connect machines that cannot reach each other directly.",
      impact: {
        major: "Connections through {region} may fail. Direct connections still work.",
        degraded: "Some connections through {region} may be slow or fail. Direct connections still work.",
      },
      units: [],
      nodes: { role: "relay", vantage: "cloudflare", slowMs: 3000 },
    },
    {
      id: "edges",
      name: "Tunnels",
      note: "Public web, TCP and UDP tunnels.",
      impact: {
        major: "Tunnels served from {region} may not be reachable.",
        degraded: "Some tunnels served from {region} may be slow or unreachable.",
      },
      units: [],
      nodes: { role: "edge", vantage: "cloudflare", slowMs: 5000 },
    },
    {
      id: "console",
      name: "Console",
      note: "The web console.",
      units: [{ id: "console_load", name: "Page load", vantage: "cloudflare", slowMs: 5000 }],
    },
    {
      id: "updates",
      name: "Downloads",
      note: "Installers and new versions.",
      units: [{ id: "release_meta", name: "Release metadata", vantage: "cloudflare", slowMs: 5000 }],
    },
    {
      id: "website",
      name: "Website",
      note: "The website and docs.",
      units: [{ id: "website_home", name: "Home page", vantage: "cloudflare", slowMs: 5000 }],
    },
    {
      id: "device_services",
      name: "Services",
      note: "What only a signed-in machine sees: sign-in, exec, ssh, file send, ENV and public tunnels.",
      admin: true,
      units: [
        { id: "api_auth", name: "Signed-in read", vantage: "@device", slowMs: 8000, line: true },
        { id: "api_signin", name: "Sign-in start", vantage: "@device", slowMs: 3000 },
        { id: "exec", name: "Exec", vantage: "@device", slowMs: 15000, line: true },
        { id: "ssh", name: "SSH", vantage: "@device", slowMs: 15000, line: true },
        { id: "send", name: "Send", vantage: "@device", slowMs: 20000, line: true },
        { id: "env", name: "ENV delivery", vantage: "@device", slowMs: 20000, line: true },
        { id: "temporary_tunnels", name: "Temporary tunnels", vantage: "@device", slowMs: 15000, line: true },
        { id: "tunnel_url", name: "Public tunnel", vantage: "@device", slowMs: 8000 },
      ],
    },
    {
      id: "device_relays",
      name: "Relays (full check)",
      note: "The full relay check (pinned certificate, 401 body) of every relay.",
      admin: true,
      units: [],
      nodes: { role: "relay", vantage: "@device", slowMs: 3000 },
    },
    {
      id: "device_edges",
      name: "Edges (full check)",
      note: "The full edge check (served by its own address) of every edge.",
      admin: true,
      units: [],
      nodes: { role: "edge", vantage: "@device", slowMs: 5000 },
    },
  ],
}
