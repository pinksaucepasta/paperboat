import type { Product } from "../compare-data"
import { cells } from "./shared"

const sources = {
  dockerUpdate:
    "https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/downloads/update-cloudflared/",
  tunnel: "https://developers.cloudflare.com/tunnel/",
  start: "https://developers.cloudflare.com/tunnel/get-started/",
  quick: "https://developers.cloudflare.com/tunnel/get-started/quick-tunnels/",
  routing: "https://developers.cloudflare.com/tunnel/concepts/routing/",
  partialSetup: "https://developers.cloudflare.com/dns/zone-setups/partial-setup/",
  downloads: "https://developers.cloudflare.com/tunnel/downloads/",
  sshInfra:
    "https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/use-cases/ssh/ssh-infrastructure-access/",
  sshBrowser:
    "https://developers.cloudflare.com/cloudflare-one/access-controls/applications/non-http/browser-rendering/",
  sshLogs: "https://developers.cloudflare.com/cloudflare-one/insights/logs/dashboard-logs/ssh-command-logs/",
  infraApps:
    "https://developers.cloudflare.com/cloudflare-one/access-controls/applications/non-http/infrastructure-apps/",
  policies: "https://developers.cloudflare.com/cloudflare-one/access-controls/policies/",
  scim: "https://developers.cloudflare.com/cloudflare-one/team-and-resources/users/scim/",
  seats: "https://developers.cloudflare.com/cloudflare-one/team-and-resources/users/seat-management/",
  logs: "https://developers.cloudflare.com/cloudflare-one/insights/logs/",
  logpush: "https://developers.cloudflare.com/cloudflare-one/insights/logs/logpush/",
  mesh: "https://developers.cloudflare.com/mesh/",
  client: "https://developers.cloudflare.com/cloudflare-one/team-and-resources/devices/cloudflare-one-client/",
  cidr: "https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/private-net/cloudflared/connect-cidr/",
  egress: "https://developers.cloudflare.com/cloudflare-one/traffic-controls/egress-policies/egress-cloudflared/",
  mcp: "https://developers.cloudflare.com/agents/model-context-protocol/cloudflare/servers-for-cloudflare/",
  token: "https://developers.cloudflare.com/fundamentals/api/get-started/create-token/",
  // The page that states the numbers as text (the HTML pricing page draws them with script).
  pricing: "https://www.cloudflare.com/plans/sase-zero-trust.md",
}

export const cloudflare: Product = {
  slug: "cloudflare-tunnel",
  label: "Cloudflare Tunnel",
  tagline: "Your own domain with two CNAME records. Your DNS stays where it is.",
  description: "Paperboat vs Cloudflare Tunnel: tunnels on any DNS provider, plus terminals, SSH, files and secrets.",
  verdict:
    "Cloudflare Tunnel and Cloudflare One publish services and private networks through Cloudflare's network, with policies, logs and filtering for organizations. Paperboat gives developers terminals, SSH, files, secrets and tunnels on their own machines; the two run side by side.",
  pickThem: [
    "You want Cloudflare's CDN, WAF and DDoS protection in front of a public site.",
    "Your domain already uses Cloudflare DNS.",
    "You need a company-wide Zero Trust setup: identity policies, device checks and web filtering.",
    "You need a client for iOS as well as Android.",
  ],
  pickUs: [
    "Your DNS is at another provider and you want a tunnel on your own domain with two CNAME records.",
    "You want terminals that keep running and replay what you missed, with SSH, files and secrets in the same tool.",
    "You want end-to-end encrypted connections between your machines, direct when possible.",
    "You want to run the tunnel server yourself.",
  ],
  glance: [
    {
      label: "Public link in one command",
      them: { text: "Quick Tunnels, with no account", source: sources.quick },
      us: "pb 3000, public, just you, or your team.",
    },
    {
      label: "Permanent addresses",
      them: { text: "Named tunnels with published hostnames", source: sources.start },
      us: "Names that stay, on every plan.",
    },
    {
      label: "Keep your DNS where it is",
      them: {
        text: "The domain must be on Cloudflare; a CNAME setup is Business or Enterprise",
        source: sources.partialSetup,
      },
      us: "Two CNAMEs at any DNS provider, certificates issued for you.",
    },
    {
      label: "Protocols",
      them: { text: "HTTP, HTTPS, TCP, SSH, RDP and SMB", source: sources.routing },
      us: "HTTP/1–3, WebSocket, gRPC, TLS passthrough, TCP and UDP.",
    },
    {
      label: "From a browser",
      them: { text: "Browser-rendered SSH, VNC and RDP", source: sources.sshBrowser },
      us: "Yes, in the web console.",
    },
    {
      label: "Keeps running when you disconnect",
      them: { text: "No", source: sources.sshBrowser },
      us: "Yes, sessions keep running on the machine.",
    },
    {
      label: "Keys handled for you",
      them: { text: "Short-lived SSH certificates", source: sources.sshInfra },
      us: "Yes, keys and host trust handled.",
    },
    {
      label: "Machines reach each other",
      them: { text: "Through Cloudflare Mesh", source: sources.mesh },
      us: "Yes, encrypted end to end.",
    },
    {
      label: "Run it yourself",
      them: { text: "The open-source cloudflared connector only", source: sources.downloads },
      us: "Your own region: tunnels and relay.",
    },
    {
      label: "How you pay",
      them: { text: "Free to 50 users, then $7 per user a month", source: sources.pricing },
      us: "By bandwidth through our servers; Team per seat.",
    },
  ],
  gains: [
    {
      title: "Tunnels on any DNS provider",
      body: "Add two CNAME records wherever your DNS is hosted. Paperboat checks them and issues the certificate.",
    },
    {
      title: "Terminals that keep running",
      body: "A session stays on the machine when your connection drops and replays what you missed. It opens in a browser too.",
    },
    {
      title: "Files, secrets and config",
      body: "Send files with resume, deliver end-to-end encrypted environment variables, and sync settings from your Git repository.",
    },
    {
      title: "Tunnels you can inspect",
      body: "pb 3000 shares a port as a public link, or one for just you or your team. Inspect and replay the requests.",
    },
    {
      title: "A region of your own",
      body: "Run the tunnel server on your own machine, on every plan, so visitors reach a server you control.",
    },
  ],
  theyWin: [
    {
      title: "CDN, WAF and DDoS protection",
      body: "Traffic through a tunnel gets Cloudflare's caching, firewall and DDoS protection.",
      source: sources.tunnel,
    },
    {
      title: "A full Zero Trust suite",
      body: "Cloudflare One adds identity and device policies, SAML and OIDC sign-in with SCIM, web filtering and logs. The Free plan covers up to 50 users.",
      source: sources.pricing,
    },
    {
      title: "Clients for phones",
      body: "The Cloudflare One Client runs on iOS, Android and ChromeOS as well as Linux, macOS and Windows. Paperboat has an early Android app and no iOS app yet.",
      source: sources.infraApps,
    },
    {
      title: "Quick Tunnels need no account",
      body: "cloudflared can print a temporary trycloudflare.com address with no Cloudflare account, and limit visitors by email one-time PIN.",
      source: sources.quick,
    },
  ],
  together:
    "They don't conflict. cloudflared can keep serving a public site through Cloudflare while Paperboat handles terminals, SSH, files and secrets on the same machine.",
  cells: cells(sources, {
    terminal_persistent: ["No", "sshBrowser"],
    terminal_replay: ["No", "sshBrowser"],
    terminal_browser: ["Yes, browser-rendered SSH, VNC and RDP", "sshBrowser"],
    terminal_share: ["No", "sshBrowser"],
    terminal_record: ["Yes, SSH command logs, encrypted with your key", "sshLogs"],
    terminal_paste: ["No", "sshBrowser"],
    exec: ["Yes, through SSH", "sshLogs"],
    ssh_keys: ["Yes, short-lived certificates", "sshInfra"],
    ssh_tools: ["Yes, scp, sftp and rsync too", "sshInfra"],
    ssh_vscode: ["Not documented", "sshInfra"],
    files_send: ["Yes, scp, sftp and rsync over SSH", "sshInfra"],
    files_inbox: ["No", "tunnel"],
    files_large: ["Yes, on private routes; public routes limit video", "routing"],
    env_secrets: ["No", "tunnel"],
    env_where: ["n/a"],
    config_sync: ["No", "tunnel"],
    tunnel_quick: ["Yes, Quick Tunnels, no account", "quick"],
    tunnel_inspect: ["No", "quick"],
    tunnel_private: ["Yes, email one-time PIN on Quick Tunnels", "quick"],
    tunnel_permanent: ["Yes, named tunnels and hostnames", "start"],
    tunnel_domains: ["Yes, on domains added to Cloudflare", "start"],
    tunnel_protocols: ["HTTP, HTTPS, TCP, SSH, RDP, SMB", "routing"],
    tunnel_dns: ["Domain on Cloudflare; CNAME setup needs Business", "partialSetup"],
    private_network: ["Yes, through Cloudflare Mesh", "mesh"],
    private_names: ["Private hostnames through routes", "mesh"],
    network_subnet: ["Yes, address ranges behind a tunnel", "cidr"],
    network_exit: ["Per hostname, through your own tunnel", "egress"],
    no_client: ["Client needed, except browser SSH", "sshBrowser"],
    containers: ["Yes for cloudflared, as a non-root user", "dockerUpdate"],
    setup_one_line: ["One install command per server", "start"],
    encryption_native: ["Encrypted to Cloudflare's network", "client"],
    encryption_public: ["Passes through Cloudflare, with WAF and CDN", "tunnel"],
    teams: ["Yes, user seats in Cloudflare One", "seats"],
    sso: ["Yes, SAML and OIDC; SCIM 2.0", "scim"],
    audit_log: ["Yes; Access logs kept 24 hours on Free", "logs"],
    audit_stream: ["Yes, Logpush; most datasets need a paid plan", "logpush"],
    record_archive: ["SSH logs: download, or Logpush on Enterprise", "sshLogs"],
    machine_approval: ["Yes, device enrollment rules", "sshInfra"],
    access_rules: ["Yes, Allow and Block policies", "policies"],
    api_tokens: ["Yes, Cloudflare API tokens", "token"],
    selfhost: ["The open-source cloudflared connector only", "downloads"],
    outage: ["Traffic runs through Cloudflare's network", "tunnel"],
    updates: ["n/a"],
    automation: ["Yes, REST API and API tokens", "start"],
    mcp: ["Yes, to manage your Cloudflare account", "mcp"],
    platforms: ["Linux, macOS, Windows; client also mobile", "infraApps"],
    pricing_model: ["Per user, $7 a month on Pay-as-you-go", "pricing"],
    free_tier: ["Yes, Zero Trust Free, up to 50 users", "pricing"],
  }),
  pricing: {
    lines: [
      "Zero Trust Free: $0, up to 50 users",
      "Pay-as-you-go: $7 per user a month",
      "Contract: custom annual price per user",
      "Log retention: 24 hours on Free, 30 days on Pay-as-you-go",
    ],
    source: sources.pricing,
  },
  switching: [
    { text: "Install Paperboat on each machine that runs cloudflared and sign in." },
    { text: "Create a Paperboat tunnel route for each published application, pointing at the same local port." },
    {
      text: "Add your domain to the route, then point its CNAME records at the targets Paperboat shows. DNS can stay at Cloudflare.",
      code: "pb tunnel route add api --name web --to http://localhost:3000\npb tunnel domain add api api.example.com --route web",
    },
    { text: "Use your Paperboat SSH host names in place of the cloudflared line in your SSH config." },
    { text: "Once traffic has moved, stop and remove the cloudflared service." },
  ],
  faq: [
    {
      q: "Do I have to move my domain off Cloudflare?",
      a: "No. Paperboat needs two CNAME records at whichever DNS provider you use, Cloudflare included.",
    },
    {
      q: "Can Paperboat replace Cloudflare Access?",
      a: "For your own machines, yes: a policy file with groups, tags and deny rules decides who reaches which machine and port. It doesn't include Cloudflare's web filtering.",
    },
    {
      q: "Is a Quick Tunnel the same as pb 3000?",
      a: "Both give a link in one command. A Quick Tunnel is a random trycloudflare.com address with no uptime guarantee; pb 3000 gives a link you can open to everyone, yourself or your team, and make permanent.",
    },
    {
      q: "Is traffic end-to-end encrypted?",
      a: "Between your own machines, yes, and direct when possible. Public links end HTTPS at Paperboat's edge, or pass through to a server you run.",
    },
  ],
}
