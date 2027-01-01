import type { Product } from "../compare-data"
import { cells } from "./shared"

// Every claim below was read on these pages in December 2026.
const sources = {
  docker: "https://goteleport.com/docs/installation/single-machine/docker/",
  matrix: "https://goteleport.com/docs/feature-matrix/",
  tshRef: "https://goteleport.com/docs/reference/cli/tsh/",
  tshGuide: "https://goteleport.com/docs/connect-your-client/teleport-clients/tsh/",
  web: "https://goteleport.com/docs/connect-your-client/teleport-clients/web-ui/",
  start: "https://goteleport.com/docs/enroll-resources/server-access/getting-started/",
  vscode: "https://goteleport.com/docs/connect-your-client/third-party/vscode/",
  joining: "https://goteleport.com/docs/zero-trust-access/authentication/joining-sessions/",
  recording: "https://goteleport.com/docs/reference/architecture/session-recording/",
  access: "https://goteleport.com/docs/identity-governance/access-requests/",
  apps: "https://goteleport.com/docs/enroll-resources/application-access/getting-started/",
  vnet: "https://goteleport.com/docs/connect-your-client/teleport-clients/vnet/",
  joinMethods: "https://goteleport.com/docs/reference/deployment/join-methods/",
  mcp: "https://goteleport.com/docs/connect-your-client/model-context-protocol/",
  pricing: "https://goteleport.com/pricing/",
}

export const teleport: Product = {
  slug: "teleport",
  label: "Teleport",
  tagline: "SSH without keys and recorded sessions, with no cluster to run.",
  description:
    "Paperboat vs Teleport: terminals, files and tunnels with no cluster to run. Teleport covers compliance at scale.",
  verdict:
    "Teleport is an access platform for servers, Kubernetes, databases, desktops and apps, built for security teams and audits, while Paperboat is for the machines you work on: terminals that keep running, files, secrets and tunnels, with nothing to host. They cover different ground, so you can run both.",
  pickThem: [
    "You need one identity-based access layer for servers, Kubernetes clusters, databases, desktops and cloud consoles.",
    "Auditors ask for just-in-time Access Requests, dual authorization, device trust or FIPS builds.",
    "You have a platform or security team to run a cluster and set up its roles.",
  ],
  pickUs: [
    "You want terminals that keep running when you disconnect and show what you missed.",
    "You want public tunnels, file sending and encrypted environment variables beside SSH.",
    "You want one install per machine and a sign-in, with no cluster to plan.",
    "You want session recording and live sharing on a free plan.",
  ],
  glance: [
    {
      label: "Shell after you disconnect",
      them: { text: "Connection resumption after network drops", source: sources.tshRef },
      us: "Sessions keep running on the machine, and replay what you missed",
    },
    {
      label: "Session recording",
      them: { text: "Yes, with playback, in every edition", source: sources.matrix },
      us: "Yes, on every plan, encrypted on the machine",
    },
    {
      label: "Share a live session",
      them: { text: "Session joining is Enterprise only", source: sources.joining },
      us: "Yes, view-only or interactive, by invite, on every plan",
    },
    {
      label: "SSH",
      them: {
        text: "Short-lived certificates; tsh ssh, tsh scp and OpenSSH with tsh config",
        source: sources.tshGuide,
      },
      us: "Keys and host trust handled; pb ssh, scp, sftp, rsync and plain ssh",
    },
    {
      label: "Kubernetes, databases, desktops",
      them: { text: "Yes, with protocol-level audit events", source: sources.matrix },
      us: "Machines and their ports",
    },
    {
      label: "Public tunnels",
      them: { text: "No; apps are for signed-in users on its proxy", source: sources.apps },
      us: "Yes, web, TCP and UDP, on your own domains",
    },
    {
      label: "Single sign-on",
      them: { text: "GitHub in Community; SAML and OIDC in Enterprise", source: sources.matrix },
      us: "OIDC and SCIM on Team, SAML as an add-on",
    },
    {
      label: "Audit log and SIEM export",
      them: { text: "Yes, in every edition", source: sources.matrix },
      us: "On every plan; export and sending to your server or S3 on Team",
    },
    {
      label: "What you run",
      them: { text: "A cluster: auth service and proxy, self-hosted or Teleport Cloud", source: sources.start },
      us: "Nothing; a region of your own if you want one",
    },
    {
      label: "Pricing",
      them: { text: "Active users and protected resources; prices on request", source: sources.pricing },
      us: "Free, Pro $8 a month, Team $15 per seat",
    },
  ],
  gains: [
    {
      title: "Terminals that keep running",
      body: "A Paperboat shell keeps running when your laptop sleeps or the network drops. Come back from any computer or the browser and see what happened while you were away.",
    },
    {
      title: "Nothing to run",
      body: "Install Paperboat on each machine and sign in. There is no auth service, proxy, wildcard DNS or certificate setup to plan.",
    },
    {
      title: "Recording and sharing on Free",
      body: "Terminal and exec recordings and live sharing are on every plan. Teleport offers session joining in Enterprise.",
    },
    {
      title: "Public tunnels",
      body: "pb 3000 gives a port a public HTTPS link in one command. Tunnels keep a permanent address on your own domain, and the request inspector can replay requests.",
    },
    {
      title: "Files, secrets and settings",
      body: "pb send puts files in a machine's Inbox. ENV delivers end-to-end encrypted variables to your terminals and commands. Config sync keeps settings the same everywhere from your Git repository.",
    },
  ],
  theyWin: [
    {
      title: "Breadth of infrastructure",
      body: "One identity layer covers SSH, Kubernetes, databases, Windows desktops, web apps, cloud consoles and MCP servers, with protocol-level audit events for each.",
      source: sources.matrix,
    },
    {
      title: "Governance and compliance",
      body: "Enterprise offers just-in-time Access Requests with reviews, dual authorization, access lists, session locks and device trust, plus FIPS builds for FedRAMP.",
      source: sources.matrix,
    },
    {
      title: "Deeper recording",
      body: "Teleport records Kubernetes, desktop, database and app sessions, offers synchronous recording that ends a session if it cannot be recorded, and BPF-based command capture.",
      source: sources.recording,
    },
    {
      title: "Machine identity",
      body: "Servers, CI jobs and workloads can join with cloud, GitHub, GitLab, Kubernetes or TPM identity instead of a stored secret, and tbot issues short-lived certificates.",
      source: sources.joinMethods,
    },
  ],
  together:
    "Teleport can stay in front of production servers, Kubernetes and databases while Paperboat covers the machines you work on: persistent terminals, files and tunnels.",
  cells: cells(sources, {
    terminal_persistent: ["Connection resumption after network drops", "tshRef"],
    terminal_replay: ["Recordings replay later with tsh play", "tshRef"],
    terminal_browser: ["Yes, a web terminal in the Web UI", "web"],
    terminal_share: ["Yes, session joining, Enterprise only", "joining"],
    terminal_record: ["Yes, with playback, in every edition", "matrix"],
    terminal_paste: ["No", "tshRef"],
    exec: ["Yes, tsh ssh host command", "tshRef"],
    ssh_keys: ["Yes, short-lived certificates", "tshGuide"],
    ssh_tools: ["tsh ssh and scp; OpenSSH with tsh config", "tshGuide"],
    ssh_vscode: ["Yes, with a Teleport-generated SSH config", "vscode"],
    files_send: ["Yes, tsh scp", "tshRef"],
    files_inbox: ["No", "tshRef"],
    files_large: ["tsh scp -r copies folders", "tshRef"],
    env_secrets: ["No", "matrix"],
    env_where: ["n/a"],
    config_sync: ["No", "matrix"],
    tunnel_quick: ["No, apps are for signed-in users", "apps"],
    tunnel_inspect: ["No; app requests are audit events", "recording"],
    tunnel_private: ["Yes, apps for signed-in users, by role", "apps"],
    tunnel_permanent: ["No public tunnels; apps sit on its proxy", "apps"],
    tunnel_domains: ["Apps use subdomains of your proxy domain", "apps"],
    tunnel_protocols: ["SSH, Kubernetes, databases, web and TCP apps", "matrix"],
    tunnel_dns: ["Self-hosted needs wildcard DNS and certificates", "apps"],
    private_network: ["VNet proxies TCP apps and SSH servers", "vnet"],
    private_names: ["Local DNS names through VNet", "vnet"],
    network_subnet: ["No, TCP apps and SSH servers you add", "vnet"],
    network_exit: ["No", "vnet"],
    no_client: ["Web UI in a browser; otherwise tsh", "web"],
    containers: ["Yes, the teleport and tbot images need none", "docker"],
    setup_one_line: ["An agent per server, joined with a token", "joinMethods"],
    encryption_native: ["End to end for SSH, unless proxy-recorded", "recording"],
    encryption_public: ["n/a"],
    teams: ["Yes, roles in every edition", "matrix"],
    sso: ["Community: GitHub; Enterprise adds SAML, OIDC", "matrix"],
    audit_log: ["Yes, structured audit log in every edition", "matrix"],
    audit_stream: ["Yes, export to SIEM in every edition", "matrix"],
    record_archive: ["Yes, any S3-compatible storage", "matrix"],
    machine_approval: ["Agents join with a token an admin issues", "joinMethods"],
    access_rules: ["Roles; full Access Requests in Enterprise", "access"],
    api_tokens: ["Yes, Machine & Workload Identity, in every edition", "matrix"],
    selfhost: ["Yes, the whole platform, or Teleport Cloud", "matrix"],
    outage: ["Not documented; Community has no multi-region HA", "matrix"],
    updates: ["Not documented; tsh update updates client tools", "tshRef"],
    automation: ["JSON output from tsh; tbot for machines", "tshRef"],
    mcp: ["Yes, to the MCP servers and databases it protects", "mcp"],
    platforms: ["tsh on Linux, macOS and Windows", "tshGuide"],
    pricing_model: ["Active users and protected resources", "pricing"],
    free_tier: ["Community Edition, self-hosted, small companies", "matrix"],
  }),
  pricing: {
    lines: [
      "Priced by monthly active users and protected resources",
      "No prices are listed; you request them on the pricing page",
      "Deploy on-premises, in the cloud or hybrid",
      "Community Edition is free for companies under 100 employees and US$10M revenue (license terms in the feature matrix)",
    ],
    source: sources.pricing,
  },
  switching: [
    {
      text: "Install Paperboat on each machine with the one-command installer and sign in. Teleport can keep running while you move machines over.",
    },
    { text: "Use pb ssh or the generated SSH host names where you used tsh ssh.", code: "pb ssh studio" },
    { text: "Start long-running work in a Paperboat terminal, and turn on recording for the terminals you want kept." },
    { text: "Keep Teleport for Kubernetes, databases and desktops, or for anything your auditors require it for." },
  ],
  faq: [
    {
      q: "Does Paperboat record sessions like Teleport?",
      a: "Yes, on every plan. Terminal and exec recordings stay encrypted on the machine and replay in the console or the terminal. Team adds recording by rule and an archive in your own S3 bucket. Teleport also records Kubernetes, desktop and database sessions.",
    },
    {
      q: "Can Paperboat replace Teleport for Kubernetes and databases?",
      a: "No. Paperboat reaches machines, their ports and the networks they are on. If you need Kubernetes, database or desktop access with audit, keep Teleport for those.",
    },
    {
      q: "Do I need to run a server?",
      a: "No. Accounts and sign-in are hosted, so there is nothing to operate. If you want your traffic on your own server, you can run your own region on every plan.",
    },
    {
      q: "Is live session sharing free?",
      a: "Yes. You can share a live terminal, view-only or interactive, on every Paperboat plan. In Teleport, session joining is available only in Enterprise.",
    },
  ],
}
